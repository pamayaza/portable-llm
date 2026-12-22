package hw

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

const gib = uint64(1) << 30

func TestParseNvidiaSMI(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []GPU
	}{
		{"single", "NVIDIA GeForce RTX 3060, 12288\n",
			[]GPU{{"NVIDIA GeForce RTX 3060", "nvidia", 12288 << 20}}},
		{"crlf and spaces", "  NVIDIA GeForce RTX 4090 ,   24564  \r\n\r\n",
			[]GPU{{"NVIDIA GeForce RTX 4090", "nvidia", 24564 << 20}}},
		{"two gpus", "NVIDIA A, 8192\nNVIDIA B, 16384\n",
			[]GPU{{"NVIDIA A", "nvidia", 8192 << 20}, {"NVIDIA B", "nvidia", 16384 << 20}}},
		{"garbage skipped", "NVIDIA-SMI has failed\n\nno comma here\nName, [N/A]\n, 100\nNVIDIA X, 4096\n",
			[]GPU{{"NVIDIA X", "nvidia", 4096 << 20}}},
		{"huge value skipped", "NVIDIA X, 18446744073709551615\n", nil},
		{"negative skipped", "NVIDIA X, -5\n", nil},
		{"empty", "", nil},
		{"name with comma", "Weird, Name, 2048\n", []GPU{{"Weird, Name", "other", 2048 << 20}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseNvidiaSMI(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestVendorOf(t *testing.T) {
	for name, want := range map[string]string{
		"NVIDIA GeForce RTX 3060": "nvidia",
		"AMD Radeon RX 7900":      "amd",
		"Intel(R) Arc A770":       "intel",
		"Some Card":               "other",
	} {
		if got := vendorOf(name); got != want {
			t.Errorf("vendorOf(%q) = %q, want %q", name, got, want)
		}
	}
}

// fakeProbes builds probes that never touch the real system.
func fakeProbes(goos, goarch, smiOut string, smiErr error, files ...string) Probes {
	set := map[string]bool{}
	for _, f := range files {
		set[f] = true
	}
	return Probes{
		GOOS:   goos,
		GOARCH: goarch,
		Run: func(name string, args ...string) (string, error) {
			if name != "nvidia-smi" {
				return "", errors.New("unexpected command " + name)
			}
			return smiOut, smiErr
		},
		FileExists: func(p string) bool { return set[p] },
		TotalRAM:   func() uint64 { return 16 * gib },
		Getenv:     func(string) string { return "" },
	}
}

func TestDetect(t *testing.T) {
	t.Run("windows nvidia and vulkan", func(t *testing.T) {
		p := fakeProbes("windows", "amd64", "NVIDIA GeForce RTX 3060, 12288\r\n", nil, `C:\Windows\System32\vulkan-1.dll`)
		got := Detect(p)
		want := Info{OS: "windows", Arch: "amd64", RAMBytes: 16 * gib,
			GPUs:      []GPU{{"NVIDIA GeForce RTX 3060", "nvidia", 12288 << 20}},
			NvidiaSMI: true, Vulkan: true}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
	t.Run("SystemRoot is honored", func(t *testing.T) {
		p := fakeProbes("windows", "amd64", "", errors.New("not found"), `D:\Win\System32\vulkan-1.dll`)
		p.Getenv = func(k string) string {
			if k == "SystemRoot" {
				return `D:\Win\`
			}
			return ""
		}
		if got := Detect(p); !got.Vulkan {
			t.Fatalf("expected Vulkan via SystemRoot, got %+v", got)
		}
	})
	t.Run("darwin maps to macos", func(t *testing.T) {
		p := fakeProbes("darwin", "arm64", "", errors.New("not found"), "/usr/lib/libvulkan.so.1")
		got := Detect(p)
		if got.OS != "macos" || got.Arch != "arm64" || got.Vulkan {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("linux vulkan paths", func(t *testing.T) {
		for _, path := range linuxVulkanLoaders {
			p := fakeProbes("linux", "amd64", "", errors.New("x"), path)
			if got := Detect(p); got.OS != "linux" || !got.Vulkan {
				t.Errorf("path %s: got %+v", path, got)
			}
		}
		if got := Detect(fakeProbes("linux", "amd64", "", errors.New("x"))); got.Vulkan {
			t.Errorf("no loader should mean no Vulkan: %+v", got)
		}
	})
	t.Run("run error means no nvidia", func(t *testing.T) {
		got := Detect(fakeProbes("linux", "amd64", "NVIDIA X, 4096\n", errors.New("exec: not found")))
		if got.NvidiaSMI || len(got.GPUs) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("nvidia-smi answered with garbage only", func(t *testing.T) {
		got := Detect(fakeProbes("linux", "amd64", "Failed to initialize NVML\n", nil))
		if got.NvidiaSMI || len(got.GPUs) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("nil probes do not panic", func(t *testing.T) {
		got := Detect(Probes{GOOS: "windows", GOARCH: "amd64"})
		if got.OS != "windows" || got.RAMBytes != 0 || got.NvidiaSMI || got.Vulkan {
			t.Fatalf("got %+v", got)
		}
	})
}

func TestChoose(t *testing.T) {
	nv := func(vramGiB uint64) Info {
		return Info{OS: "windows", Arch: "amd64", NvidiaSMI: true, Vulkan: true,
			GPUs: []GPU{{"NVIDIA X", "nvidia", vramGiB * gib}}}
	}
	all := []string{"cpu", "cuda", "vulkan"}
	tests := []struct {
		name      string
		info      Info
		available []string
		size      int64
		backend   string
		layers    int
		reasonHas string
	}{
		{"cuda fits", nv(12), all, int64(4 * gib), "cuda", -1, "fits"},
		{"cuda exactly 1.2x", nv(12), all, int64(10 * gib), "cuda", -1, "fits"},
		{"cuda does not fit", nv(8), all, int64(10 * gib), "cuda", 0, "does not fit"},
		{"nvidia but no cuda runtime uses vulkan", nv(12), []string{"cpu", "vulkan"}, int64(4 * gib), "vulkan", -1, "Vulkan"},
		{"vulkan only by loader, VRAM unknown", Info{Vulkan: true}, all, int64(gib), "vulkan", 0, "could not be measured"},
		{"vulkan by listed GPU", Info{GPUs: []GPU{{"AMD", "amd", 16 * gib}}}, []string{"vulkan", "cpu"}, int64(gib), "vulkan", -1, "fits"},
		{"vulkan too big", Info{Vulkan: true, GPUs: []GPU{{"Intel", "intel", 2 * gib}}}, all, int64(8 * gib), "vulkan", 0, "does not fit"},
		{"no gpu uses cpu", Info{OS: "linux"}, all, int64(gib), "cpu", 0, "CPU"},
		{"gpu but pack is cpu only", nv(24), []string{"cpu"}, int64(gib), "cpu", 0, "CPU"},
		{"no cpu runtime picks first available", Info{}, []string{"vulkan"}, int64(gib), "vulkan", 0, "no CPU runtime"},
		{"nothing available", Info{OS: "macos", Arch: "arm64"}, nil, int64(gib), "", 0, "no runtime for this system (macos/arm64)"},
		{"zero model size", nv(1), all, 0, "cuda", -1, "fits"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Choose(tc.info, tc.available, tc.size)
			if got.Backend != tc.backend || got.GPULayers != tc.layers {
				t.Fatalf("got %+v, want backend %q layers %d", got, tc.backend, tc.layers)
			}
			if got.Reason == "" || !strings.Contains(got.Reason, tc.reasonHas) {
				t.Fatalf("reason %q does not contain %q", got.Reason, tc.reasonHas)
			}
		})
	}
}

func TestFallbacks(t *testing.T) {
	tests := []struct {
		name      string
		first     string
		available []string
		want      []string
	}{
		{"all from cuda", "cuda", []string{"cpu", "vulkan", "cuda"}, []string{"cuda", "vulkan", "cpu"}},
		{"from vulkan", "vulkan", []string{"cpu", "vulkan", "cuda"}, []string{"vulkan", "cpu"}},
		{"from cpu", "cpu", []string{"cpu", "vulkan", "cuda"}, []string{"cpu"}},
		{"skips unavailable", "cuda", []string{"cpu", "cuda"}, []string{"cuda", "cpu"}},
		{"no cpu available", "cuda", []string{"vulkan", "cuda"}, []string{"cuda", "vulkan"}},
		{"first not available", "vulkan", []string{"cpu", "cuda"}, []string{"cpu"}},
		{"unknown first", "metal", []string{"cpu", "cuda"}, []string{"cuda", "cpu"}},
		{"duplicates and junk", "cuda", []string{"cuda", "cuda", "cpu", "foo"}, []string{"cuda", "cpu"}},
		{"nothing available", "cuda", nil, []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Fallbacks(tc.first, tc.available)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseMemInfo(t *testing.T) {
	tests := []struct {
		in   string
		want uint64
	}{
		{"MemTotal:       16384000 kB\nMemFree: 1 kB\n", 16384000 << 10},
		{"MemFree: 5 kB\nMemTotal: 2048 kB\r\n", 2048 << 10},
		{"MemTotal: abc kB\n", 0},
		{"MemTotal:\n", 0},
		{"", 0},
	}
	for _, tc := range tests {
		if got := parseMemInfo(tc.in); got != tc.want {
			t.Errorf("parseMemInfo(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestParseSysctlMemsize(t *testing.T) {
	if got := parseSysctlMemsize("17179869184\n"); got != 17179869184 {
		t.Errorf("got %d", got)
	}
	if got := parseSysctlMemsize("garbage"); got != 0 {
		t.Errorf("got %d", got)
	}
}

func TestDefaultProbesShape(t *testing.T) {
	p := DefaultProbes()
	if p.GOOS == "" || p.GOARCH == "" || p.Run == nil || p.FileExists == nil || p.TotalRAM == nil || p.Getenv == nil {
		t.Fatalf("incomplete default probes: %+v", p)
	}
	// TotalRAM only reads memory counters (no external command on Windows/Linux).
	if p.GOOS != "darwin" && p.TotalRAM() == 0 {
		t.Error("TotalRAM returned 0 on this host")
	}
}
