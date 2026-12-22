package releases

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const fixtureTag = "b12842"

// fixtureJSON returns the raw GitHub-shaped fixture (three releases, one draft).
func fixtureJSON(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "releases.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fixtureRelease returns the b12842 release as List would parse it.
func fixtureRelease(t *testing.T) Release {
	t.Helper()
	var wire []wireRelease
	if err := json.Unmarshal(fixtureJSON(t), &wire); err != nil {
		t.Fatal(err)
	}
	for _, r := range convert(wire) {
		if r.Tag == fixtureTag {
			return r
		}
	}
	t.Fatalf("fixture has no release %s", fixtureTag)
	return Release{}
}

func ids(ts []Target) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}

func byID(t *testing.T, ts []Target, id string) Target {
	t.Helper()
	for _, x := range ts {
		if x.ID == id {
			return x
		}
	}
	t.Fatalf("no target %q in %v", id, ids(ts))
	return Target{}
}

// withoutAssets returns a copy of r without the named assets.
func withoutAssets(r Release, names ...string) Release {
	drop := map[string]bool{}
	for _, n := range names {
		drop[n] = true
	}
	out := r
	out.Assets = nil
	for _, a := range r.Assets {
		if !drop[a.Name] {
			out.Assets = append(out.Assets, a)
		}
	}
	return out
}

func names(tag string, list ...string) Release {
	r := Release{Tag: tag}
	for _, n := range list {
		r.Assets = append(r.Assets, Asset{Name: n, SHA256: strings.Repeat("a", 64)})
	}
	return r
}

func TestTargetsFixture(t *testing.T) {
	got := ids(Targets(fixtureRelease(t)))
	want := []string{
		"windows-amd64-cpu",
		"windows-amd64-vulkan",
		"windows-amd64-cuda-13.5",
		"windows-amd64-cuda-12.4",
		"windows-arm64-cpu",
		"windows-arm64-vulkan",
		"linux-amd64-cpu",
		"linux-amd64-vulkan",
		"linux-amd64-cuda-13.5",
		"linux-amd64-cuda-12.8",
		"linux-arm64-cpu",
		"linux-arm64-vulkan",
		"linux-arm64-cuda-13.5",
		"macos-arm64-cpu",
		"macos-amd64-cpu",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("target IDs\n got %v\nwant %v", got, want)
	}
}

func TestTargetsFilesAndLabels(t *testing.T) {
	ts := Targets(fixtureRelease(t))

	cpu := byID(t, ts, "windows-amd64-cpu")
	if cpu.OS != "windows" || cpu.Arch != "amd64" || cpu.Backend != "cpu" {
		t.Errorf("windows-amd64-cpu fields: %+v", cpu)
	}
	if cpu.Archive.Name != "llama-b12842-bin-win-cpu-x64.zip" || len(cpu.Extra) != 0 {
		t.Errorf("windows-amd64-cpu archive %q extras %d", cpu.Archive.Name, len(cpu.Extra))
	}
	if cpu.Label != "Windows, Intel or AMD PC (CPU)" {
		t.Errorf("label %q", cpu.Label)
	}
	if cpu.Archive.URL == "" || cpu.Archive.Size <= 0 {
		t.Errorf("archive lost its URL or size: %+v", cpu.Archive)
	}

	if l := byID(t, ts, "windows-amd64-vulkan").Label; l != "Windows, graphics card (Vulkan)" {
		t.Errorf("vulkan label %q", l)
	}

	cuda := byID(t, ts, "windows-amd64-cuda-13.5")
	if cuda.Label != "Windows, NVIDIA card (CUDA 13.5)" || cuda.Backend != "cuda" {
		t.Errorf("cuda target: %+v", cuda)
	}
	if cuda.Archive.Name != "llama-b12842-bin-win-cuda-13.5-x64.zip" ||
		len(cuda.Extra) != 1 || cuda.Extra[0].Name != "cudart-llama-bin-win-cuda-13.5-x64.zip" {
		t.Errorf("windows cuda files: %q + %+v", cuda.Archive.Name, cuda.Extra)
	}

	lin := byID(t, ts, "linux-arm64-cuda-13.5")
	if lin.OS != "linux" || lin.Arch != "arm64" ||
		lin.Archive.Name != "llama-b12842-bin-ubuntu-cuda-13.5-arm64.tar.gz" ||
		len(lin.Extra) != 1 || lin.Extra[0].Name != "cudart-llama-b12842-bin-ubuntu-cuda-13.5-arm64.tar.gz" {
		t.Errorf("linux arm64 cuda: %+v", lin)
	}
	if a := byID(t, ts, "linux-amd64-vulkan").Archive.Name; a != "llama-b12842-bin-ubuntu-vulkan-x64.tar.gz" {
		t.Errorf("linux vulkan archive %q", a)
	}
	if a := byID(t, ts, "linux-arm64-cpu").Archive.Name; a != "llama-b12842-bin-ubuntu-arm64.tar.gz" {
		t.Errorf("linux arm64 cpu archive %q", a)
	}

	mac := byID(t, ts, "macos-arm64-cpu")
	if mac.OS != "macos" || mac.Arch != "arm64" || mac.Backend != "cpu" ||
		mac.Archive.Name != "llama-b12842-bin-macos-arm64.tar.gz" {
		t.Errorf("macos arm64: %+v", mac)
	}
	if !strings.Contains(mac.Note, "Metal") {
		t.Errorf("the macOS note must mention Metal: %q", mac.Note)
	}
	if a := byID(t, ts, "macos-amd64-cpu").Archive.Name; a != "llama-b12842-bin-macos-x64.tar.gz" {
		t.Errorf("macos intel archive %q", a)
	}

	for _, x := range ts {
		if x.Label == "" || x.Note == "" {
			t.Errorf("%s has no label or note", x.ID)
		}
	}
}

func TestTargetsIgnoreOtherAssets(t *testing.T) {
	for _, n := range []string{
		"llama-b12842-bin-android-arm64.tar.gz",
		"llama-b12842-bin-android-arm64-snapdragon.tar.gz",
		"llama-b12842-bin-linux-arm64-snapdragon.tar.gz",
		"llama-b12842-bin-ubuntu-s390x.tar.gz",
		"llama-b12842-bin-ubuntu-rocm-10.0-x64.tar.gz",
		"llama-b12842-bin-ubuntu-sycl-fp16-x64.tar.gz",
		"llama-b12842-bin-ubuntu-openvino-2026.4.1-x64.tar.gz",
		"llama-b12842-bin-win-rocm-10.0-x64.zip",
		"llama-b12842-bin-win-sycl-x64.zip",
		"llama-b12842-bin-win-opencl-adreno-arm64.zip",
		"llama-b12842-bin-win-cuda-13.5-arm64.zip",
		"cudart-llama-bin-win-cuda-13.5-arm64.zip",
		"llama-b12842-xcframework.zip",
		"llama-b12842-ui.tar.gz",
	} {
		if got := Targets(names(fixtureTag, n)); len(got) != 0 {
			t.Errorf("%s produced %v", n, ids(got))
		}
	}
}

func TestTargetsOmitMissingExtra(t *testing.T) {
	r := withoutAssets(fixtureRelease(t),
		"cudart-llama-bin-win-cuda-12.4-x64.zip",
		"cudart-llama-b12842-bin-ubuntu-cuda-13.5-x64.tar.gz")
	got := ids(Targets(r))
	for _, gone := range []string{"windows-amd64-cuda-12.4", "linux-amd64-cuda-13.5"} {
		for _, id := range got {
			if id == gone {
				t.Errorf("%s must be omitted when its cudart is missing", gone)
			}
		}
	}
	for _, kept := range []string{"windows-amd64-cuda-13.5", "linux-amd64-cuda-12.8", "linux-arm64-cuda-13.5", "windows-amd64-cpu"} {
		found := false
		for _, id := range got {
			found = found || id == kept
		}
		if !found {
			t.Errorf("%s should still be offered: %v", kept, got)
		}
	}
}

func TestTargetsOmitMissingArchive(t *testing.T) {
	// The cudart file alone is not a target.
	r := withoutAssets(fixtureRelease(t), "llama-b12842-bin-win-cuda-12.4-x64.zip", "llama-b12842-bin-macos-arm64.tar.gz")
	for _, id := range ids(Targets(r)) {
		if id == "windows-amd64-cuda-12.4" || id == "macos-arm64-cpu" {
			t.Errorf("%s must be omitted without its archive", id)
		}
	}
}

func TestTargetsOnlyMatchTheReleaseTag(t *testing.T) {
	r := names("b12842",
		"llama-b12000-bin-win-cpu-x64.zip",
		"llama-b12842-bin-ubuntu-cuda-12.8-x64.tar.gz",
		"cudart-llama-b12000-bin-ubuntu-cuda-12.8-x64.tar.gz")
	if got := Targets(r); len(got) != 0 {
		t.Errorf("assets of another tag matched: %v", ids(got))
	}
	// The tag is matched literally, not as a pattern.
	r = names("b1.2", "llama-bX12-bin-win-cpu-x64.zip")
	if got := Targets(r); len(got) != 0 {
		t.Errorf("tag treated as a regular expression: %v", ids(got))
	}
	if got := Targets(names("", "llama--bin-win-cpu-x64.zip")); got != nil {
		t.Errorf("a release without a tag produced %v", ids(got))
	}
}

func TestTargetsCUDAVersionsCompareByNumber(t *testing.T) {
	r := names("b1",
		"llama-b1-bin-win-cuda-12.4-x64.zip", "cudart-llama-bin-win-cuda-12.4-x64.zip",
		"llama-b1-bin-win-cuda-12.10-x64.zip", "cudart-llama-bin-win-cuda-12.10-x64.zip",
		"llama-b1-bin-win-cuda-9.2-x64.zip", "cudart-llama-bin-win-cuda-9.2-x64.zip",
		"llama-b1-bin-win-cuda-x64.zip", "llama-b1-bin-win-cuda-1..2-x64.zip")
	want := []string{"windows-amd64-cuda-12.10", "windows-amd64-cuda-12.4", "windows-amd64-cuda-9.2"}
	if got := ids(Targets(r)); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestVerified(t *testing.T) {
	ts := Targets(fixtureRelease(t))
	cases := map[string]bool{
		"windows-amd64-cpu":       true,
		"windows-amd64-cuda-13.5": true,  // archive and cudart both have a digest
		"windows-amd64-cuda-12.4": true,  // idem
		"windows-arm64-vulkan":    false, // no digest field at all
		"linux-amd64-vulkan":      false, // digest is null
		"linux-arm64-cuda-13.5":   false, // the archive has one, its cudart has an empty digest
		"macos-amd64-cpu":         false, // sha1 digest is ignored
		"macos-arm64-cpu":         true,
	}
	for id, want := range cases {
		if got := byID(t, ts, id).Verified(); got != want {
			t.Errorf("%s Verified() = %v, want %v", id, got, want)
		}
	}
	if (Target{}).Verified() {
		t.Error("an empty target is not verified")
	}
}

func TestParseDigest(t *testing.T) {
	good := strings.Repeat("ab12", 16)
	cases := []struct{ in, want string }{
		{"sha256:" + good, good},
		{"SHA256:" + strings.ToUpper(good), good},
		{"  sha256:" + good + " ", good},
		{"", ""},
		{"sha256:", ""},
		{"sha256:" + good[:63], ""},
		{"sha256:" + good + "0", ""},
		{"sha256:" + strings.Repeat("z", 64), ""},
		{"sha1:" + good[:40], ""},
		{"md5:" + good[:32], ""},
		{good, ""},
		{"sha512:" + good, ""},
	}
	for _, c := range cases {
		if got := parseDigest(c.in); got != c.want {
			t.Errorf("parseDigest(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRecommend(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	ok := func(tag string, age time.Duration) Release {
		r := names(tag, "llama-"+tag+"-bin-win-cpu-x64.zip")
		r.Published = now.Add(-age)
		return r
	}
	noWin := func(tag string, age time.Duration) Release {
		r := names(tag, "llama-"+tag+"-bin-ubuntu-x64.tar.gz")
		r.Published = now.Add(-age)
		return r
	}
	h := time.Hour

	cases := []struct {
		name    string
		in      []Release
		wantTag string
		wantOK  bool
	}{
		{"empty", nil, "", false},
		{"none offers windows cpu", []Release{noWin("b3", 48*h), noWin("b2", 72*h)}, "", false},
		{"newest is fresh, older one is a day old", []Release{ok("b3", 2*h), ok("b2", 30*h), ok("b1", 90*h)}, "b2", true},
		{"exactly 24 hours counts as old enough", []Release{ok("b2", 1*h), ok("b1", 24*h)}, "b1", true},
		{"just under 24 hours does not", []Release{ok("b2", 1*h), ok("b1", 24*h-time.Minute)}, "b2", true},
		{"nothing is old enough: the newest wins", []Release{ok("b1", 10*h), ok("b2", 3*h), ok("b0", 20*h)}, "b2", true},
		{"unsorted input", []Release{ok("b1", 100*h), ok("b3", 1*h), ok("b2", 50*h)}, "b2", true},
		{"newest old release lacks windows cpu", []Release{ok("b4", 1*h), noWin("b3", 40*h), ok("b2", 60*h)}, "b2", true},
		{"only a fresh one offers it", []Release{noWin("b3", 40*h), ok("b2", 2*h)}, "b2", true},
		{"a single old release", []Release{ok("b1", 500*h)}, "b1", true},
	}
	for _, c := range cases {
		in := append([]Release(nil), c.in...)
		got, found := Recommend(in, now)
		if found != c.wantOK || got.Tag != c.wantTag {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", c.name, got.Tag, found, c.wantTag, c.wantOK)
		}
		if !reflect.DeepEqual(in, c.in) {
			t.Errorf("%s: Recommend modified its input", c.name)
		}
	}
}

func TestRecommendUnknownPublishTime(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	unknown := names("b9", "llama-b9-bin-win-cpu-x64.zip") // zero Published
	old := names("b8", "llama-b8-bin-win-cpu-x64.zip")
	old.Published = now.Add(-48 * time.Hour)
	got, ok := Recommend([]Release{unknown, old}, now)
	if !ok || got.Tag != "b8" {
		t.Fatalf("a release of unknown age must not count as a day old, got %q %v", got.Tag, ok)
	}
	got, ok = Recommend([]Release{unknown}, now)
	if !ok || got.Tag != "b9" {
		t.Fatalf("it is still the fallback, got %q %v", got.Tag, ok)
	}
}
