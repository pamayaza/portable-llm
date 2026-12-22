package releases

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Backends a target can use.
const (
	BackendCPU    = "cpu"
	BackendVulkan = "vulkan"
	BackendCUDA   = "cuda"
)

// Target is one way to run llama.cpp that a release offers: the operating
// system, the processor, the backend and the files that provide it.
type Target struct {
	// ID is a stable identifier such as "windows-amd64-cuda-12.4".
	ID string
	// OS is windows, linux or macos. Arch is amd64 or arm64 (the manifest names).
	OS, Arch string
	// Backend is cpu, vulkan or cuda.
	Backend string
	// Label is a plain-English name for a beginner.
	Label string
	// Note is one sentence of advice that goes with the label.
	Note string
	// Archive is the main runtime archive.
	Archive Asset
	// Extra holds further archives the target needs, such as the CUDA runtime
	// libraries.
	Extra []Asset
}

// Verified reports whether GitHub published a SHA-256 for the archive and for
// every extra file, so that the whole download can be checked.
func (t Target) Verified() bool {
	if t.Archive.SHA256 == "" {
		return false
	}
	for _, e := range t.Extra {
		if e.SHA256 == "" {
			return false
		}
	}
	return true
}

const cudaVersion = `(\d+(?:\.\d+)*)`

// Targets returns every target the release offers, in a fixed order: Windows
// first, then Linux, then macOS; inside one system CPU comes before Vulkan
// before CUDA, and CUDA versions are listed newest first. A target whose files
// are not all present in the release is left out. Every other asset (Android,
// s390x, ROCm, SYCL, OpenVINO, OpenCL, XCFramework, UI, Snapdragon, Windows
// CUDA on ARM) is ignored.
func Targets(r Release) []Target {
	if r.Tag == "" {
		return nil
	}
	assets := make(map[string]Asset, len(r.Assets))
	for _, a := range r.Assets {
		if _, dup := assets[a.Name]; !dup {
			assets[a.Name] = a
		}
	}
	tag := regexp.QuoteMeta(r.Tag)
	winCuda := regexp.MustCompile(`^llama-` + tag + `-bin-win-cuda-` + cudaVersion + `-x64\.zip$`)
	linuxCuda := regexp.MustCompile(`^llama-` + tag + `-bin-ubuntu-cuda-` + cudaVersion + `-(x64|arm64)\.tar\.gz$`)

	// The CUDA versions found for each system, discovered from the asset names.
	winVersions := map[string]bool{}
	linuxVersions := map[string]map[string]bool{"x64": {}, "arm64": {}}
	for name := range assets {
		if m := winCuda.FindStringSubmatch(name); m != nil {
			winVersions[m[1]] = true
		}
		if m := linuxCuda.FindStringSubmatch(name); m != nil {
			linuxVersions[m[2]][m[1]] = true
		}
	}

	var out []Target
	add := func(t Target, archive string, extras ...string) {
		a, ok := assets[archive]
		if !ok {
			return
		}
		t.Archive = a
		for _, name := range extras {
			e, ok := assets[name]
			if !ok {
				return
			}
			t.Extra = append(t.Extra, e)
		}
		out = append(out, t)
	}

	const (
		cpuNote    = "Works on any computer of this kind, but it is slower than a graphics card."
		vulkanNote = "Works with most graphics cards from NVIDIA, AMD and Intel; it needs an up-to-date graphics driver."
		cudaNote   = "Fastest on NVIDIA cards; it needs a recent NVIDIA driver. The CUDA runtime files are included."
	)

	// Windows.
	for _, arch := range []string{"amd64", "arm64"} {
		suffix, who, pc := "x64", "Windows", "Intel or AMD PC"
		if arch == "arm64" {
			suffix, who, pc = "arm64", "Windows on ARM", "ARM PC, such as Snapdragon"
		}
		add(Target{ID: "windows-" + arch + "-cpu", OS: "windows", Arch: arch, Backend: BackendCPU,
			Label: who + ", " + pc + " (CPU)", Note: cpuNote},
			"llama-"+r.Tag+"-bin-win-cpu-"+suffix+".zip")
		add(Target{ID: "windows-" + arch + "-vulkan", OS: "windows", Arch: arch, Backend: BackendVulkan,
			Label: who + ", graphics card (Vulkan)", Note: vulkanNote},
			"llama-"+r.Tag+"-bin-win-vulkan-"+suffix+".zip")
		if arch == "amd64" {
			for _, v := range newestFirst(winVersions) {
				add(Target{ID: "windows-amd64-cuda-" + v, OS: "windows", Arch: arch, Backend: BackendCUDA,
					Label: "Windows, NVIDIA card (CUDA " + v + ")", Note: cudaNote},
					"llama-"+r.Tag+"-bin-win-cuda-"+v+"-x64.zip",
					"cudart-llama-bin-win-cuda-"+v+"-x64.zip")
			}
		}
	}

	// Linux.
	for _, arch := range []string{"amd64", "arm64"} {
		suffix, who, pc := "x64", "Linux", "Intel or AMD PC"
		if arch == "arm64" {
			suffix, who, pc = "arm64", "Linux on ARM", "ARM PC"
		}
		add(Target{ID: "linux-" + arch + "-cpu", OS: "linux", Arch: arch, Backend: BackendCPU,
			Label: who + ", " + pc + " (CPU)", Note: cpuNote},
			"llama-"+r.Tag+"-bin-ubuntu-"+suffix+".tar.gz")
		add(Target{ID: "linux-" + arch + "-vulkan", OS: "linux", Arch: arch, Backend: BackendVulkan,
			Label: who + ", graphics card (Vulkan)", Note: vulkanNote},
			"llama-"+r.Tag+"-bin-ubuntu-vulkan-"+suffix+".tar.gz")
		for _, v := range newestFirst(linuxVersions[suffix]) {
			add(Target{ID: "linux-" + arch + "-cuda-" + v, OS: "linux", Arch: arch, Backend: BackendCUDA,
				Label: who + ", NVIDIA card (CUDA " + v + ")", Note: cudaNote},
				"llama-"+r.Tag+"-bin-ubuntu-cuda-"+v+"-"+suffix+".tar.gz",
				"cudart-llama-"+r.Tag+"-bin-ubuntu-cuda-"+v+"-"+suffix+".tar.gz")
		}
	}

	// macOS: Metal graphics support is part of the one build for each chip.
	const macNote = "Apple's Metal graphics support is included in this build, so the graphics chip is used automatically."
	add(Target{ID: "macos-arm64-cpu", OS: "macos", Arch: "arm64", Backend: BackendCPU,
		Label: "Mac with an Apple chip (M1 or newer)", Note: macNote},
		"llama-"+r.Tag+"-bin-macos-arm64.tar.gz")
	add(Target{ID: "macos-amd64-cpu", OS: "macos", Arch: "amd64", Backend: BackendCPU,
		Label: "Mac with an Intel chip", Note: macNote},
		"llama-"+r.Tag+"-bin-macos-x64.tar.gz")

	return out
}

// newestFirst returns the keys of a set of dotted version numbers, highest
// first and compared number by number, so that 12.10 comes before 12.4.
func newestFirst(set map[string]bool) []string {
	versions := make([]string, 0, len(set))
	for v := range set {
		versions = append(versions, v)
	}
	sort.Slice(versions, func(i, j int) bool { return compareVersions(versions[i], versions[j]) > 0 })
	return versions
}

// compareVersions compares two dotted numbers such as "12.4" and "13.5".
func compareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		x, y := part(pa, i), part(pb, i)
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// part returns the i-th number of a split version, 0 when it is missing or
// too large to matter.
func part(parts []string, i int) int {
	if i >= len(parts) {
		return 0
	}
	n, err := strconv.Atoi(parts[i])
	if err != nil {
		return 0
	}
	return n
}
