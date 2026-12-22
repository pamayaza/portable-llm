package runtime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"
)

// tent is one entry of a synthetic tar.gz.
type tent struct {
	name string
	data string
	mode int64 // zero means 0644 for files and 0755 for folders
	typ  byte  // zero means a regular file
	link string
}

func tarEntries(t *testing.T, tw *tar.Writer, ents []tent) {
	t.Helper()
	for _, e := range ents {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
			if typ == tar.TypeDir {
				mode = 0o755
			}
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: mode, Linkname: e.link}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.data))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.data)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func tarGzBytes(t *testing.T, ents ...tent) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	tarEntries(t, tw, ents)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// tgz writes a tar.gz into base/zips and returns its path.
func (e *env) tgz(name string, ents ...tent) string {
	e.t.Helper()
	p := filepath.Join(e.base, "zips", name)
	if err := os.WriteFile(p, tarGzBytes(e.t, ents...), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) optsOS(archive, osName string) AddOptions {
	o := e.opts(archive)
	o.OS = osName
	return o
}

// baseEnts are the entries every valid synthetic release needs.
func baseEnts() []tent {
	return []tent{
		{name: "llama-b1/", typ: tar.TypeDir},
		{name: "llama-b1/llama-server", data: "SERVER", mode: 0o755},
		{name: "llama-b1/LICENSE", data: "TAR LICENSE"},
	}
}

func with(extra ...tent) []tent { return append(baseEnts(), extra...) }

func wantRegular(t *testing.T, p, content string) {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("%s is not a regular file: %v", p, fi.Mode())
	}
	b, err := os.ReadFile(p)
	if err != nil || string(b) != content {
		t.Fatalf("%s holds %q (%v), want %q", p, b, err, content)
	}
}

func wantExec(t *testing.T, p string, exec bool) {
	t.Helper()
	if goruntime.GOOS == "windows" {
		return // Windows has no executable bit
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm()&0o111 != 0; got != exec {
		t.Fatalf("%s: executable = %v, want %v (mode %v)", p, got, exec, fi.Mode())
	}
}

func TestAddTarGzHappyPath(t *testing.T) {
	cases := []struct {
		osName string
		libs   []string
	}{
		{"linux", []string{"libggml.so", "libggml.so.1"}},
		{"macos", []string{"libggml.dylib", "libggml.1.dylib"}},
	}
	for _, c := range cases {
		t.Run(c.osName, func(t *testing.T) {
			e := newEnv(t)
			a := e.tgz("llama.tar.gz", with(
				tent{name: "llama-b1/" + c.libs[0], data: "LIB", mode: 0o755},
				tent{name: "llama-b1/" + c.libs[1], data: "LIB", mode: 0o755},
				tent{name: "llama-b1/llama-cli", data: "CLI", mode: 0o755},
				tent{name: "llama-b1/notes.txt", data: "NOTES"},
			)...)
			opts := e.optsOS(a, c.osName)
			opts.ExpectedSHA256 = sum(string(zipBytesOf(t, a)))
			rt, err := Add(opts)
			if err != nil {
				t.Fatal(err)
			}
			wantPath := "bin/" + c.osName + "/cpu/llama-b1"
			if rt.Path != wantPath {
				t.Fatalf("path = %q, want %q", rt.Path, wantPath)
			}
			dir := filepath.Join(e.root, filepath.FromSlash(wantPath))
			wantRegular(t, filepath.Join(dir, "llama-server"), "SERVER")
			wantRegular(t, filepath.Join(dir, c.libs[0]), "LIB")
			wantRegular(t, filepath.Join(dir, "notes.txt"), "NOTES")
			wantExec(t, filepath.Join(dir, "llama-server"), true)
			wantExec(t, filepath.Join(dir, "llama-cli"), true)
			wantExec(t, filepath.Join(dir, c.libs[1]), true)
			wantExec(t, filepath.Join(dir, "notes.txt"), false)
			wantExec(t, filepath.Join(dir, "LICENSE"), false)
			if e.read(LicenseDest) != "TAR LICENSE" {
				t.Fatal("the license of the tar was not used")
			}
			got, ok := e.manifest().FindRuntime(c.osName, "amd64", "cpu")
			if !ok || got != rt {
				t.Fatalf("manifest entry = %+v, want %+v", got, rt)
			}
			entries, _ := os.ReadDir(filepath.Join(e.root, "data"))
			if len(entries) != 0 {
				t.Fatalf("temporary folders left in data/: %v", entries)
			}
		})
	}
}

func TestAddTarGzLicenseFallbackAndShallowest(t *testing.T) {
	t.Run("shallowest license wins", func(t *testing.T) {
		e := newEnv(t)
		a := e.tgz("l.tar.gz",
			tent{name: "r/llama-server", data: "S", mode: 0o755},
			tent{name: "r/third_party/LICENSE.md", data: "DEEP"},
			tent{name: "r/LICENSE.txt", data: "SHALLOW"},
		)
		if _, err := Add(e.optsOS(a, "linux")); err != nil {
			t.Fatal(err)
		}
		if e.read(LicenseDest) != "SHALLOW" {
			t.Fatal("the shallowest license should win")
		}
	})
	t.Run("LicenseFile used when the tar has none", func(t *testing.T) {
		e := newEnv(t)
		a := e.tgz("l.tar.gz", tent{name: "llama-server", data: "S", mode: 0o755})
		opts := e.optsOS(a, "linux")
		opts.LicenseFile = e.file("mine.txt", "FILE LICENSE")
		if _, err := Add(opts); err != nil {
			t.Fatal(err)
		}
		if e.read(LicenseDest) != "FILE LICENSE" {
			t.Fatal("LicenseFile was not used")
		}
	})
	t.Run("no license at all", func(t *testing.T) {
		e := newEnv(t)
		a := e.tgz("l.tar.gz", tent{name: "llama-server", data: "S", mode: 0o755})
		before := e.snapshot()
		_, err := Add(e.optsOS(a, "linux"))
		mustFail(t, err, "LICENSE", "LicenseFile")
		e.assertSame(before)
	})
	t.Run("server missing", func(t *testing.T) {
		e := newEnv(t)
		a := e.tgz("l.tar.gz", tent{name: "llama-cli", data: "S", mode: 0o755}, tent{name: "LICENSE", data: "L"})
		before := e.snapshot()
		_, err := Add(e.optsOS(a, "linux"))
		mustFail(t, err, "llama-server")
		e.assertSame(before)
	})
}

func TestAddTarGzMaterializesLinkChains(t *testing.T) {
	e := newEnv(t)
	a := e.tgz("l.tar.gz", with(
		tent{name: "llama-b1/libllama.so.1.1.0", data: "LIBLLAMA", mode: 0o755},
		tent{name: "llama-b1/libllama.so.1", typ: tar.TypeSymlink, link: "libllama.so.1.1.0", mode: 0o777},
		tent{name: "llama-b1/libllama.so", typ: tar.TypeSymlink, link: "libllama.so.1", mode: 0o777},
		tent{name: "llama-b1/plain.txt", data: "PLAIN"},
		tent{name: "llama-b1/plain-link.txt", typ: tar.TypeSymlink, link: "./plain.txt", mode: 0o777},
	)...)
	if _, err := Add(e.optsOS(a, "linux")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.root, "bin", "linux", "cpu", "llama-b1")
	for _, n := range []string{"libllama.so.1.1.0", "libllama.so.1", "libllama.so"} {
		wantRegular(t, filepath.Join(dir, n), "LIBLLAMA")
		wantExec(t, filepath.Join(dir, n), true)
	}
	wantRegular(t, filepath.Join(dir, "plain-link.txt"), "PLAIN")
	wantExec(t, filepath.Join(dir, "plain-link.txt"), false)
}

func TestAddTarGzLinksBeforeTargetsAndAcrossFolders(t *testing.T) {
	e := newEnv(t)
	a := e.tgz("l.tar.gz",
		tent{name: "r/libx.dylib", typ: tar.TypeSymlink, link: "libx.1.dylib"}, // two hops, both before the file
		tent{name: "r/libx.1.dylib", typ: tar.TypeSymlink, link: "../shared/libx.1.1.dylib"},
		tent{name: "r/sub/up.so", typ: tar.TypeSymlink, link: "../../shared/libx.1.1.dylib"},
		tent{name: "shared/libx.1.1.dylib", data: "SHARED", mode: 0o755},
		tent{name: "r/llama-server", data: "S", mode: 0o755},
		tent{name: "r/LICENSE", data: "L"},
	)
	rt, err := Add(e.optsOS(a, "macos"))
	if err != nil {
		t.Fatal(err)
	}
	if rt.Path != "bin/macos/cpu/r" {
		t.Fatalf("path = %q", rt.Path)
	}
	dir := filepath.Join(e.root, "bin", "macos", "cpu")
	wantRegular(t, filepath.Join(dir, "r", "libx.dylib"), "SHARED")
	wantRegular(t, filepath.Join(dir, "r", "libx.1.dylib"), "SHARED")
	wantRegular(t, filepath.Join(dir, "r", "sub", "up.so"), "SHARED")
	wantRegular(t, filepath.Join(dir, "shared", "libx.1.1.dylib"), "SHARED")
}

func TestAddTarGzServerCanBeALink(t *testing.T) {
	e := newEnv(t)
	a := e.tgz("l.tar.gz",
		tent{name: "r/llama-server", typ: tar.TypeSymlink, link: "llama-server-real"},
		tent{name: "r/llama-server-real", data: "REAL", mode: 0o644}, // no executable bit in the archive
		tent{name: "r/LICENSE", data: "L"},
	)
	rt, err := Add(e.optsOS(a, "linux"))
	if err != nil {
		t.Fatal(err)
	}
	if rt.Path != "bin/linux/cpu/r" {
		t.Fatalf("path = %q", rt.Path)
	}
	p := filepath.Join(e.root, "bin", "linux", "cpu", "r", "llama-server")
	wantRegular(t, p, "REAL")
	wantExec(t, p, true)
}

func TestAddTarGzLinkChainLength(t *testing.T) {
	chain := func(n int) []tent {
		ents := with(tent{name: "llama-b1/real.so", data: "REAL"})
		for i := 0; i < n; i++ {
			next := "l" + strconv.Itoa(i+1)
			if i == n-1 {
				next = "real.so"
			}
			ents = append(ents, tent{name: "llama-b1/l" + strconv.Itoa(i), typ: tar.TypeSymlink, link: next})
		}
		return ents
	}
	t.Run("8 links work", func(t *testing.T) {
		e := newEnv(t)
		if _, err := Add(e.optsOS(e.tgz("c.tar.gz", chain(8)...), "linux")); err != nil {
			t.Fatal(err)
		}
		wantRegular(t, filepath.Join(e.root, "bin", "linux", "cpu", "llama-b1", "l0"), "REAL")
	})
	t.Run("9 links are refused", func(t *testing.T) {
		e := newEnv(t)
		a := e.tgz("c.tar.gz", chain(9)...)
		before := e.snapshot()
		_, err := Add(e.optsOS(a, "linux"))
		mustFail(t, err, "llama-b1/l0", "longer than 8")
		e.assertSame(before)
	})
}

func TestAddTarGzRejectsBadLinks(t *testing.T) {
	cases := []struct {
		name string
		ents []tent
		link string // the link that must be named in the error
		want string
	}{
		{"absolute target", with(tent{name: "llama-b1/l", typ: tar.TypeSymlink, link: "/etc/hosts"}), "llama-b1/l", "absolute"},
		{"escape through dotdot", with(tent{name: "llama-b1/l", typ: tar.TypeSymlink, link: "../../outside"}), "llama-b1/l", "leaves the extraction folder"},
		{"escape from the root", with(tent{name: "l", typ: tar.TypeSymlink, link: "../x"}), "l", "leaves the extraction folder"},
		{"escape hidden in the middle", with(tent{name: "llama-b1/l", typ: tar.TypeSymlink, link: "a/../../../x"}), "llama-b1/l", "leaves the extraction folder"},
		{"missing target", with(tent{name: "llama-b1/l", typ: tar.TypeSymlink, link: "nope.so"}), "llama-b1/l", "does not exist"},
		{"missing target of the second link", with(
			tent{name: "llama-b1/l1", typ: tar.TypeSymlink, link: "l2"},
			tent{name: "llama-b1/l2", typ: tar.TypeSymlink, link: "nope.so"}), "llama-b1/l1", "does not exist"},
		{"loop", with(
			tent{name: "llama-b1/a", typ: tar.TypeSymlink, link: "b"},
			tent{name: "llama-b1/b", typ: tar.TypeSymlink, link: "a"}), "llama-b1/a", "loop"},
		{"link to itself", with(tent{name: "llama-b1/a", typ: tar.TypeSymlink, link: "a"}), "llama-b1/a", "loop"},
		{"target is a folder", with(
			tent{name: "llama-b1/sub/", typ: tar.TypeDir},
			tent{name: "llama-b1/l", typ: tar.TypeSymlink, link: "sub"}), "llama-b1/l", "folder"},
		{"target is the root", with(tent{name: "llama-b1/l", typ: tar.TypeSymlink, link: ".."}), "llama-b1/l", "extraction folder itself"},
		{"backslash in target", with(tent{name: "llama-b1/l", typ: tar.TypeSymlink, link: `sub\x`}), "llama-b1/l", "backslash"},
		{"colon in target", with(tent{name: "llama-b1/l", typ: tar.TypeSymlink, link: "C:x"}), "llama-b1/l", `":"`},
		{"empty target", with(tent{name: "llama-b1/l", typ: tar.TypeSymlink, link: ""}), "llama-b1/l", "empty"},
		{"control character in target", with(tent{name: "llama-b1/l", typ: tar.TypeSymlink, link: "a\x01b"}), "llama-b1/l", "control character"},
		{"link named like a file", with(tent{name: "llama-b1/llama-server", typ: tar.TypeSymlink, link: "LICENSE"}), "llama-server", "more than once"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			a := e.tgz("bad.tar.gz", c.ents...)
			before := e.snapshot()
			_, err := Add(e.optsOS(a, "linux"))
			mustFail(t, err, c.link, c.want)
			e.assertSame(before) // nothing left in the pack or next to it
		})
	}
}

func TestAddTarGzRejectsUnsafeNames(t *testing.T) {
	names := []string{
		"../evil.txt",
		"a/../../evil.txt",
		"/abs/evil.txt",
		`..\evil.txt`,
		`sub\evil.txt`,
		"C:/evil.txt",
		"C:evil.txt",
		"a//b.txt",
		"./evil.txt",
		"a/./evil.txt",
		"evil.txt:stream",
		"CON",
		"dir/nul.txt",
		"aux.dll",
		"trailingdot./x",
		"trailingspace /x",
		"bad\x01name",
		"bad\nname",
	}
	for _, name := range names {
		t.Run(strings.NewReplacer("/", "_", `\`, "_", ":", "_", "\x01", "CTL", "\n", "NL", " ", "_").Replace(name), func(t *testing.T) {
			e := newEnv(t)
			a := e.tgz("evil.tar.gz", with(tent{name: name, data: "EVIL"})...)
			before := e.snapshot()
			_, err := Add(e.optsOS(a, "linux"))
			mustFail(t, err, "unsafe entry")
			e.assertSame(before)
		})
	}
	t.Run("unsafe link name", func(t *testing.T) {
		e := newEnv(t)
		a := e.tgz("evil.tar.gz", with(tent{name: "../l", typ: tar.TypeSymlink, link: "llama-b1/LICENSE"})...)
		before := e.snapshot()
		_, err := Add(e.optsOS(a, "linux"))
		mustFail(t, err, "unsafe entry")
		e.assertSame(before)
	})
	t.Run("unsafe folder name", func(t *testing.T) {
		e := newEnv(t)
		a := e.tgz("evil.tar.gz", with(tent{name: "../dir/", typ: tar.TypeDir})...)
		before := e.snapshot()
		_, err := Add(e.optsOS(a, "linux"))
		mustFail(t, err, "unsafe entry")
		e.assertSame(before)
	})
}

func TestAddTarGzRejectsSpecialEntries(t *testing.T) {
	cases := map[string]tent{
		"hard link":    {name: "llama-b1/h", typ: tar.TypeLink, link: "llama-b1/LICENSE"},
		"char device":  {name: "llama-b1/dev", typ: tar.TypeChar},
		"block device": {name: "llama-b1/blk", typ: tar.TypeBlock},
		"pipe":         {name: "llama-b1/pipe", typ: tar.TypeFifo},
	}
	wants := map[string]string{"hard link": "hard link", "char device": "device", "block device": "device", "pipe": "pipe"}
	for name, ent := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			a := e.tgz("sp.tar.gz", with(ent)...)
			before := e.snapshot()
			_, err := Add(e.optsOS(a, "linux"))
			mustFail(t, err, ent.name, wants[name])
			e.assertSame(before)
		})
	}
}

func TestAddTarGzRejectsDuplicates(t *testing.T) {
	cases := map[string][]tent{
		"same file twice":    with(tent{name: "llama-b1/x.so", data: "1"}, tent{name: "llama-b1/x.so", data: "2"}),
		"different case":     with(tent{name: "llama-b1/x.so", data: "1"}, tent{name: "llama-b1/X.SO", data: "2"}),
		"link and file":      with(tent{name: "llama-b1/x.so", data: "1"}, tent{name: "llama-b1/X.so", typ: tar.TypeSymlink, link: "LICENSE"}),
		"folder then file":   with(tent{name: "llama-b1/d/", typ: tar.TypeDir}, tent{name: "llama-b1/d", data: "1"}),
		"file then folder":   with(tent{name: "llama-b1/d", data: "1"}, tent{name: "llama-b1/d/", typ: tar.TypeDir}),
		"folder then a link": with(tent{name: "llama-b1/d/", typ: tar.TypeDir}, tent{name: "llama-b1/d", typ: tar.TypeSymlink, link: "LICENSE"}),
		"file under a file":  with(tent{name: "llama-b1/f", data: "1"}, tent{name: "llama-b1/f/g", data: "2"}),
	}
	for name, ents := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			a := e.tgz("dup.tar.gz", ents...)
			before := e.snapshot()
			_, err := Add(e.optsOS(a, "linux"))
			mustFail(t, err) // each case fails for its own reason
			e.assertSame(before)
		})
	}
}

func TestAddTarGzByteBudget(t *testing.T) {
	t.Run("one highly compressible entry", func(t *testing.T) {
		e := newEnv(t)
		// 4 MiB of zeros compresses to a few KiB.
		a := e.tgz("bomb.tar.gz", with(tent{name: "llama-b1/big.bin", data: strings.Repeat("\x00", 4<<20)})...)
		setLimits(t, 1<<20, 100)
		before := e.snapshot()
		_, err := Add(e.optsOS(a, "linux"))
		mustFail(t, err, "zip-bomb")
		e.assertSame(before)
	})
	t.Run("header that understates the size of the data that follows", func(t *testing.T) {
		e := newEnv(t)
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gw)
		tarEntries(t, tw, with(tent{name: "llama-b1/small.bin", data: "tiny"}))
		if err := tw.Flush(); err != nil {
			t.Fatal(err)
		}
		// Instead of the next header, 4 MiB of compressible junk.
		if _, err := gw.Write(bytes.Repeat([]byte("A"), 4<<20)); err != nil {
			t.Fatal(err)
		}
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(e.base, "zips", "lie.tar.gz")
		if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		setLimits(t, 1<<20, 100)
		before := e.snapshot()
		_, err := Add(e.optsOS(p, "linux"))
		mustFail(t, err, "lie.tar.gz")
		e.assertSame(before)
	})
	t.Run("the stream itself is bounded", func(t *testing.T) {
		e := newEnv(t)
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gw)
		for i := 0; i < 4; i++ {
			// Each entry drags a 900 KiB extended header along: the file
			// contents stay tiny but the decompressed stream keeps growing.
			h := &tar.Header{
				Name: "f" + strconv.Itoa(i), Typeflag: tar.TypeReg, Mode: 0o644, Size: 1,
				PAXRecords: map[string]string{"comment": strings.Repeat("a", 900<<10)},
			}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(e.base, "zips", "pax.tar.gz")
		if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		setLimits(t, 1<<20, 100)
		before := e.snapshot()
		_, err := Add(e.optsOS(p, "linux"))
		mustFail(t, err, "zip-bomb")
		e.assertSame(before)
	})
	t.Run("copies of links are charged to the budget", func(t *testing.T) {
		e := newEnv(t)
		big := strings.Repeat("a", 600<<10)
		a := e.tgz("copies.tar.gz", with(
			tent{name: "llama-b1/lib.so.1", data: big},
			tent{name: "llama-b1/lib.so", typ: tar.TypeSymlink, link: "lib.so.1"},
		)...)
		setLimits(t, 1<<20, 100)
		before := e.snapshot()
		_, err := Add(e.optsOS(a, "linux"))
		mustFail(t, err, "zip-bomb")
		e.assertSame(before)

		// Without the link the same archive fits.
		e2 := newEnv(t)
		a2 := e2.tgz("fits.tar.gz", with(tent{name: "llama-b1/lib.so.1", data: big})...)
		if _, err := Add(e2.optsOS(a2, "linux")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("across archives", func(t *testing.T) {
		e := newEnv(t)
		main := e.tgz("a.tar.gz", with(tent{name: "llama-b1/a.bin", data: strings.Repeat("a", 600<<10)})...)
		extra := e.tgz("b.tar.gz", tent{name: "b.bin", data: strings.Repeat("b", 600<<10)})
		setLimits(t, 1<<20, 100)
		opts := e.optsOS(main, "linux")
		opts.ExtraArchives = []string{extra}
		before := e.snapshot()
		_, err := Add(opts)
		mustFail(t, err, "zip-bomb")
		e.assertSame(before)
	})
	t.Run("under the cap works", func(t *testing.T) {
		e := newEnv(t)
		a := e.tgz("ok.tar.gz", with(tent{name: "llama-b1/x.so.1", data: "x"}, tent{name: "llama-b1/x.so", typ: tar.TypeSymlink, link: "x.so.1"})...)
		setLimits(t, 1<<20, 10)
		if _, err := Add(e.optsOS(a, "linux")); err != nil {
			t.Fatal(err)
		}
	})
}

func TestAddTarGzEntryCap(t *testing.T) {
	t.Run("files", func(t *testing.T) {
		e := newEnv(t)
		ents := with()
		for i := 0; i < 20; i++ {
			ents = append(ents, tent{name: "llama-b1/f" + strconv.Itoa(i), data: "x"})
		}
		a := e.tgz("many.tar.gz", ents...)
		setLimits(t, 1<<30, 10)
		before := e.snapshot()
		_, err := Add(e.optsOS(a, "linux"))
		mustFail(t, err, "too many entries")
		e.assertSame(before)
	})
	t.Run("links and folders count too", func(t *testing.T) {
		e := newEnv(t)
		ents := with(tent{name: "llama-b1/real", data: "x"})
		for i := 0; i < 20; i++ {
			ents = append(ents, tent{name: "llama-b1/l" + strconv.Itoa(i), typ: tar.TypeSymlink, link: "real"})
		}
		a := e.tgz("links.tar.gz", ents...)
		setLimits(t, 1<<30, 10)
		before := e.snapshot()
		_, err := Add(e.optsOS(a, "linux"))
		mustFail(t, err, "too many entries")
		e.assertSame(before)
	})
	t.Run("shared across archives", func(t *testing.T) {
		e := newEnv(t)
		main := e.tgz("a.tar.gz", with(tent{name: "llama-b1/a", data: "x"})...) // 4 entries
		extra := e.tgz("b.tar.gz", tent{name: "b1", data: "x"}, tent{name: "b2", data: "x"}, tent{name: "b3", data: "x"})
		setLimits(t, 1<<30, 6)
		opts := e.optsOS(main, "linux")
		opts.ExtraArchives = []string{extra}
		before := e.snapshot()
		_, err := Add(opts)
		mustFail(t, err, "too many entries", "b.tar.gz")
		e.assertSame(before)
	})
}

func TestAddMixedArchiveFormats(t *testing.T) {
	t.Run("zip main and tar.gz extra", func(t *testing.T) {
		e := newEnv(t)
		main := e.zip("llama.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"})
		extra := e.tgz("cuda.tar.gz",
			tent{name: "cudart.dll", data: "CUDART"},
			tent{name: "cudart-link.dll", typ: tar.TypeSymlink, link: "cudart.dll"},
		)
		opts := e.opts(main)
		opts.Backend = "cuda"
		opts.ExtraArchives = []string{extra}
		if _, err := Add(opts); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(e.root, "bin", "windows", "cuda")
		wantRegular(t, filepath.Join(dir, "llama-server.exe"), "S")
		wantRegular(t, filepath.Join(dir, "cudart.dll"), "CUDART")
		wantRegular(t, filepath.Join(dir, "cudart-link.dll"), "CUDART")
	})
	t.Run("tar.gz main and zip extra overwriting it", func(t *testing.T) {
		e := newEnv(t)
		main := e.tgz("llama.tar.gz", with(tent{name: "llama-b1/x.so", data: "OLD"})...)
		extra := e.zip("extra.zip", ent{name: "llama-b1/x.so", data: "NEW"})
		opts := e.optsOS(main, "linux")
		opts.ExtraArchives = []string{extra}
		if _, err := Add(opts); err != nil {
			t.Fatal(err)
		}
		wantRegular(t, filepath.Join(e.root, "bin", "linux", "cpu", "llama-b1", "x.so"), "NEW")
	})
	t.Run("a bad tar.gz extra rolls everything back", func(t *testing.T) {
		e := newEnv(t)
		main := e.zip("llama.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"})
		extra := e.tgz("extra.tar.gz", tent{name: "../evil.dll", data: "EVIL"})
		opts := e.opts(main)
		opts.ExtraArchives = []string{extra}
		before := e.snapshot()
		_, err := Add(opts)
		mustFail(t, err, "extra.tar.gz", "unsafe entry")
		e.assertSame(before)
	})
}

func TestAddTarGzRollbackKeepsOldRuntime(t *testing.T) {
	e := newEnv(t)
	if _, err := Add(e.optsOS(e.tgz("v1.tar.gz", with()...), "linux")); err != nil {
		t.Fatal(err)
	}
	before := e.snapshot()
	bad := e.tgz("v2.tar.gz", with(tent{name: "llama-b1/l", typ: tar.TypeSymlink, link: "missing"})...)
	_, err := Add(e.optsOS(bad, "linux"))
	mustFail(t, err, "llama-b1/l")
	e.assertSame(before)
}

func TestAddDetectsFormatByContentNotByName(t *testing.T) {
	t.Run("tar.gz named .zip", func(t *testing.T) {
		e := newEnv(t)
		a := e.tgz("looks-like.zip", with()...)
		if _, err := Add(e.optsOS(a, "linux")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("zip named .tar.gz", func(t *testing.T) {
		e := newEnv(t)
		p := filepath.Join(e.base, "zips", "looks-like.tar.gz")
		if err := os.WriteFile(p, zipBytes(t, ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"}), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Add(e.opts(p)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run(".tgz name", func(t *testing.T) {
		e := newEnv(t)
		a := e.tgz("llama.tgz", with()...)
		if _, err := Add(e.optsOS(a, "linux")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("empty zip is recognised as a zip", func(t *testing.T) {
		e := newEnv(t)
		a := e.zip("empty.zip")
		before := e.snapshot()
		_, err := Add(e.opts(a))
		mustFail(t, err, "llama-server.exe") // it was read as a zip: only the missing server is reported
		e.assertSame(before)
	})
}

func TestAddRejectsUnsupportedOrBrokenArchives(t *testing.T) {
	e := newEnv(t)
	good := tarGzBytes(t, with()...)
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"garbage text", []byte("this is not an archive at all"), "not a supported archive"},
		{"empty file", nil, "is empty"},
		{"one byte of gzip magic", []byte{0x1f}, "not a supported archive"},
		{"two bytes of zip magic", []byte{0x50, 0x4b}, "not a supported archive"},
		{"spanned zip marker", []byte{0x50, 0x4b, 0x07, 0x08, 0, 0, 0, 0}, "not a supported archive"},
		{"plain tar without gzip", func() []byte {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			tarEntries(t, tw, with())
			tw.Close()
			return b.Bytes()
		}(), "not a supported archive"},
		{"xz", []byte{0xfd, '7', 'z', 'X', 'Z', 0x00, 0, 0}, "not a supported archive"},
		{"gzip magic with a broken header", []byte{0x1f, 0x8b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, ".tar.gz"},
		{"truncated tar.gz", good[:len(good)/2], "corrupt"},
		{"gzip of something that is not a tar", func() []byte {
			var b bytes.Buffer
			gw := gzip.NewWriter(&b)
			gw.Write([]byte(strings.Repeat("just some text, not a tar archive. ", 100)))
			gw.Close()
			return b.Bytes()
		}(), "corrupt"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(e.base, "zips", "in.bin")
			if err := os.WriteFile(p, c.data, 0o644); err != nil {
				t.Fatal(err)
			}
			before := e.snapshot()
			_, err := Add(e.optsOS(p, "linux"))
			mustFail(t, err, c.want)
			if c.name == "garbage text" {
				mustFail(t, err, ".zip", ".tar.gz") // the message names the supported formats
			}
			e.assertSame(before)
		})
	}
}

// TestAddTarGzVerifiesGzipTrailer checks that damage that does not touch the
// tar structure (a flipped content byte, a cut or altered CRC trailer) is
// still reported, as the zip path does through its per-file CRC.
func TestAddTarGzVerifiesGzipTrailer(t *testing.T) {
	const payload = "PAYLOAD-PAYLOAD"
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(gw)
	tarEntries(t, tw, with(tent{name: "llama-b1/libx.so", data: payload, mode: 0o755}))
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	good := buf.Bytes()

	flipped := append([]byte(nil), good...)
	i := bytes.Index(flipped, []byte(payload))
	if i < 0 {
		t.Fatal("the stored content was not found in the uncompressed gzip stream")
	}
	flipped[i] = 'X'
	badCRC := append([]byte(nil), good...)
	badCRC[len(badCRC)-8] ^= 0xff // first byte of the CRC32 field
	cases := []struct {
		name string
		data []byte
	}{
		{"flipped content byte", flipped},
		{"altered CRC32", badCRC},
		{"missing trailer", good[:len(good)-8]},
		{"partly missing trailer", good[:len(good)-3]},
	}
	e := newEnv(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(e.base, "zips", "damaged.tar.gz")
			if err := os.WriteFile(p, c.data, 0o644); err != nil {
				t.Fatal(err)
			}
			before := e.snapshot()
			_, err := Add(e.optsOS(p, "linux"))
			mustFail(t, err, "corrupt")
			e.assertSame(before)
		})
	}

	t.Run("undamaged copy is accepted", func(t *testing.T) {
		p := filepath.Join(e.base, "zips", "fine.tar.gz")
		if err := os.WriteFile(p, good, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Add(e.optsOS(p, "linux")); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDetectKind(t *testing.T) {
	cases := []struct {
		head []byte
		want archiveKind
		ok   bool
	}{
		{[]byte{0x50, 0x4b, 0x03, 0x04}, kindZip, true},
		{[]byte{0x50, 0x4b, 0x05, 0x06}, kindZip, true},
		{[]byte{0x1f, 0x8b}, kindTarGz, true},
		{[]byte{0x1f, 0x8b, 0x08, 0x00}, kindTarGz, true},
		{[]byte{0x50, 0x4b, 0x07, 0x08}, 0, false},
		{[]byte{0x50, 0x4b, 0x03}, 0, false},
		{[]byte{0x1f}, 0, false},
		{nil, 0, false},
		{[]byte("hello"), 0, false},
	}
	for _, c := range cases {
		got, ok := detectKind(c.head)
		if got != c.want || ok != c.ok {
			t.Errorf("detectKind(% x) = %v, %v; want %v, %v", c.head, got, ok, c.want, c.ok)
		}
	}
}

func TestCheckLinkTarget(t *testing.T) {
	good := []string{"libx.so.1", "./libx.so", "../lib/libx.so", "a/b/c.so"}
	for _, g := range good {
		if err := checkLinkTarget(g); err != nil {
			t.Errorf("target %q should be accepted: %v", g, err)
		}
	}
	bad := []string{"", "/abs", `a\b`, "C:x", "a:b", "x\x00y", "x\ty", strings.Repeat("a", maxLinkTargetLen+1)}
	for _, b := range bad {
		if err := checkLinkTarget(b); err == nil {
			t.Errorf("target %q should be rejected", b)
		}
	}
}

func TestFetchArchiveFeedsAddTarGz(t *testing.T) {
	e := newEnv(t)
	z := tarGzBytes(t, with(
		tent{name: "llama-b1/libllama.so.1", data: "LIB", mode: 0o755},
		tent{name: "llama-b1/libllama.so", typ: tar.TypeSymlink, link: "libllama.so.1"},
	)...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(z) }))
	defer srv.Close()
	dest := filepath.Join(e.base, "zips", "llama-b1-bin-ubuntu-x64.tar.gz")
	if err := FetchArchive(context.Background(), srv.URL, dest, sum(string(z))); err != nil {
		t.Fatal(err)
	}
	opts := e.optsOS(dest, "linux")
	opts.ExpectedSHA256 = sum(string(z))
	rt, err := Add(opts)
	if err != nil {
		t.Fatal(err)
	}
	if rt.Path != "bin/linux/cpu/llama-b1" {
		t.Fatalf("path = %q", rt.Path)
	}
	wantRegular(t, filepath.Join(e.root, "bin", "linux", "cpu", "llama-b1", "libllama.so"), "LIB")
	if e.read(LicenseDest) != "TAR LICENSE" {
		t.Fatal("license from the tar was not stored")
	}
}
