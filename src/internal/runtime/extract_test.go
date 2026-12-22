package runtime

import (
	"os"
	"strings"
	"testing"
)

func TestAddRejectsUnsafeEntries(t *testing.T) {
	names := []string{
		"../evil.txt",
		"a/../../evil.txt",
		"a/b/../../../evil.txt",
		"/abs/evil.txt",
		"/evil.txt",
		`..\evil.txt`,
		`a\..\..\evil.txt`,
		`sub\evil.txt`,
		`\evil.txt`,
		"C:/evil.txt",
		`C:\evil.txt`,
		"C:evil.txt",
		"a//b.txt",
		"./evil.txt",
		"a/./evil.txt",
		"evil.txt:stream",
		"CON",
		"dir/nul.txt",
		"aux.dll",
		"trailingdot./x",
		"bad\x00name",
		"bad\nname",
	}
	for _, name := range names {
		t.Run(strings.NewReplacer("/", "_", `\`, "_", ":", "_", "\x00", "NUL", "\n", "NL").Replace(name), func(t *testing.T) {
			e := newEnv(t)
			z := e.zip("evil.zip",
				ent{name: "llama-server.exe", data: "S"},
				ent{name: "LICENSE", data: "L"},
				ent{name: name, data: "EVIL"},
			)
			before := e.snapshot()
			_, err := Add(e.opts(z))
			mustFail(t, err, "unsafe entry")
			e.assertSame(before) // nothing written anywhere, inside or outside the pack
		})
	}
}

func TestAddRejectsUnsafeExtraZip(t *testing.T) {
	e := newEnv(t)
	main := e.zip("llama.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"})
	extra := e.zip("extra.zip", ent{name: "../evil.dll", data: "EVIL"})
	opts := e.opts(main)
	opts.ExtraArchives = []string{extra}
	before := e.snapshot()
	_, err := Add(opts)
	mustFail(t, err, "extra.zip", "unsafe entry")
	e.assertSame(before)
}

func TestAddRejectsSymlinkAndSpecialEntries(t *testing.T) {
	cases := map[string]os.FileMode{
		"symlink": os.ModeSymlink | 0o777,
		"device":  os.ModeDevice | 0o644,
		"pipe":    os.ModeNamedPipe | 0o644,
	}
	for name, mode := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			z := e.zip("l.zip",
				ent{name: "llama-server.exe", data: "S"},
				ent{name: "LICENSE", data: "L"},
				ent{name: "link", data: "/etc/passwd", mode: mode},
			)
			before := e.snapshot()
			_, err := Add(e.opts(z))
			mustFail(t, err, "link")
			e.assertSame(before)
		})
	}
}

func TestAddRejectsDuplicateFileInOneZip(t *testing.T) {
	e := newEnv(t)
	z := e.zip("l.zip",
		ent{name: "llama-server.exe", data: "S"},
		ent{name: "LICENSE", data: "L"},
		ent{name: "x.dll", data: "ONE"},
		ent{name: "X.DLL", data: "TWO"},
	)
	before := e.snapshot()
	_, err := Add(e.opts(z))
	mustFail(t, err, "more than once")
	e.assertSame(before)
}

func setLimits(t *testing.T, bytes int64, entries int) {
	t.Helper()
	ob, oe := MaxUncompressedBytes, MaxEntries
	MaxUncompressedBytes, MaxEntries = bytes, entries
	t.Cleanup(func() { MaxUncompressedBytes, MaxEntries = ob, oe })
}

func TestAddZipBombCaps(t *testing.T) {
	t.Run("bytes in one entry", func(t *testing.T) {
		e := newEnv(t)
		// 4 MiB of zeros compresses to a few KiB.
		z := e.zip("bomb.zip",
			ent{name: "llama-server.exe", data: "S"},
			ent{name: "LICENSE", data: "L"},
			ent{name: "big.bin", data: strings.Repeat("\x00", 4<<20)},
		)
		setLimits(t, 1<<20, 100)
		before := e.snapshot()
		_, err := Add(e.opts(z))
		mustFail(t, err, "zip-bomb")
		e.assertSame(before)
	})
	t.Run("bytes across zips", func(t *testing.T) {
		e := newEnv(t)
		main := e.zip("a.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"}, ent{name: "a.bin", data: strings.Repeat("a", 600<<10)})
		extra := e.zip("b.zip", ent{name: "b.bin", data: strings.Repeat("b", 600<<10)})
		setLimits(t, 1<<20, 100)
		opts := e.opts(main)
		opts.ExtraArchives = []string{extra}
		before := e.snapshot()
		_, err := Add(opts)
		mustFail(t, err, "zip-bomb")
		e.assertSame(before)
	})
	t.Run("entry count", func(t *testing.T) {
		e := newEnv(t)
		ents := []ent{{name: "llama-server.exe", data: "S"}, {name: "LICENSE", data: "L"}}
		for i := 0; i < 20; i++ {
			ents = append(ents, ent{name: "f" + string(rune('a'+i)), data: "x"})
		}
		z := e.zip("many.zip", ents...)
		setLimits(t, 1<<30, 10)
		before := e.snapshot()
		_, err := Add(e.opts(z))
		mustFail(t, err, "too many entries")
		e.assertSame(before)
	})
	t.Run("under the caps works", func(t *testing.T) {
		e := newEnv(t)
		z := e.zip("ok.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"})
		setLimits(t, 1<<20, 10)
		if _, err := Add(e.opts(z)); err != nil {
			t.Fatal(err)
		}
	})
}
