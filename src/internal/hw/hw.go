package hw

import (
	"strconv"
	"strings"
)

// Vendor names reported in GPU.Vendor.
const (
	VendorNVIDIA = "nvidia"
	VendorAMD    = "amd"
	VendorIntel  = "intel"
	VendorOther  = "other"
)

// GPU is one graphics card found on the host.
type GPU struct {
	Name   string
	Vendor string // "nvidia", "amd", "intel" or "other"
	// VRAMBytes is the dedicated video memory in bytes (0 when unknown).
	VRAMBytes uint64
}

// Info describes the host as far as it could be detected.
type Info struct {
	// OS uses manifest names: "windows", "linux" or "macos".
	OS string
	// Arch uses manifest names: "amd64" or "arm64".
	Arch     string
	RAMBytes uint64
	GPUs     []GPU
	// NvidiaSMI is true when nvidia-smi ran and listed at least one GPU.
	NvidiaSMI bool
	// Vulkan is true when a Vulkan loader library is installed.
	Vulkan bool
}

// Probes holds every interaction with the real system, so tests can replace
// them. Nil function fields are treated as "nothing found".
type Probes struct {
	// GOOS and GOARCH are Go runtime names (for example "darwin").
	GOOS, GOARCH string
	// Run runs a command and returns its standard output.
	Run func(name string, args ...string) (string, error)
	// FileExists reports whether a regular file exists at path.
	FileExists func(path string) bool
	// TotalRAM returns the installed RAM in bytes (0 when unknown).
	TotalRAM func() uint64
	// Getenv reads an environment variable; nil means "none set".
	Getenv func(key string) string
}

// Detect inspects the host through p and returns what it found. It never
// fails: anything that cannot be detected is simply left empty.
func Detect(p Probes) Info {
	info := Info{OS: manifestOS(p.GOOS), Arch: p.GOARCH}
	if p.TotalRAM != nil {
		info.RAMBytes = p.TotalRAM()
	}

	if p.Run != nil {
		out, err := p.Run("nvidia-smi", "--query-gpu=name,memory.total", "--format=csv,noheader,nounits")
		if err == nil {
			info.GPUs = parseNvidiaSMI(out)
			info.NvidiaSMI = len(info.GPUs) > 0
		}
		// nvidia-smi only knows NVIDIA cards. On Windows, ask the system for the
		// other display adapters too (AMD, Intel), so the page can name them.
		if info.OS == "windows" {
			if out, err := p.Run("powershell", "-NoProfile", "-NonInteractive", "-Command", windowsAdapterQuery); err == nil {
				info.GPUs = mergeAdapters(info.GPUs, parseAdapterNames(out))
			}
		}
	}

	info.Vulkan = hasVulkan(p, info.OS)
	return info
}

func manifestOS(goos string) string {
	if goos == "darwin" {
		return "macos"
	}
	return goos
}

var linuxVulkanLoaders = []string{
	"/usr/lib/x86_64-linux-gnu/libvulkan.so.1",
	"/usr/lib64/libvulkan.so.1",
	"/usr/lib/libvulkan.so.1",
	"/usr/lib/aarch64-linux-gnu/libvulkan.so.1",
}

func hasVulkan(p Probes, os string) bool {
	if p.FileExists == nil {
		return false
	}
	switch os {
	case "windows":
		root := ""
		if p.Getenv != nil {
			root = p.Getenv("SystemRoot")
		}
		if root == "" {
			root = `C:\Windows`
		}
		root = strings.TrimRight(root, `\/`)
		return p.FileExists(root + `\System32\vulkan-1.dll`)
	case "linux":
		for _, path := range linuxVulkanLoaders {
			if p.FileExists(path) {
				return true
			}
		}
	}
	return false
}

// parseNvidiaSMI parses the output of
// "nvidia-smi --query-gpu=name,memory.total --format=csv,noheader,nounits",
// where each line looks like "NVIDIA GeForce RTX 3060, 12288" (memory in MiB).
// Blank and malformed lines are skipped.
func parseNvidiaSMI(out string) []GPU {
	var gpus []GPU
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line) // also removes a trailing \r
		i := strings.LastIndex(line, ",")
		if i < 0 {
			continue
		}
		name := strings.TrimSpace(line[:i])
		mib, err := strconv.ParseUint(strings.TrimSpace(line[i+1:]), 10, 64)
		if name == "" || err != nil || mib > (^uint64(0))>>20 {
			continue
		}
		gpus = append(gpus, GPU{Name: name, Vendor: vendorOf(name), VRAMBytes: mib << 20})
	}
	return gpus
}

func vendorOf(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "nvidia"), strings.Contains(n, "geforce"), strings.Contains(n, "quadro"), strings.Contains(n, "tesla"):
		return VendorNVIDIA
	case strings.Contains(n, "amd"), strings.Contains(n, "radeon"):
		return VendorAMD
	case strings.Contains(n, "intel"):
		return VendorIntel
	}
	return VendorOther
}
