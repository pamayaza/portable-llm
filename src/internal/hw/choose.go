package hw

import "fmt"

// Choice is the backend picked for this host.
type Choice struct {
	// Backend is "cuda", "vulkan" or "cpu"; empty when the pack has no runtime
	// usable on this system.
	Backend string
	// GPULayers is the number of layers to offload: -1 means everything, 0 none.
	GPULayers int
	// Reason is a one-sentence explanation meant for the user.
	Reason string
}

// backendOrder is the preference order, fastest first.
var backendOrder = []string{"cuda", "vulkan", "cpu"}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// Choose picks a backend. available lists the backends the pack ships for
// this OS and architecture; modelSize is the model file size in bytes.
func Choose(info Info, available []string, modelSize int64) Choice {
	var backend, why string
	switch {
	case info.NvidiaSMI && contains(available, "cuda"):
		backend, why = "cuda", "An NVIDIA GPU was found and the pack includes a CUDA runtime."
	case (info.Vulkan || len(info.GPUs) > 0) && contains(available, "vulkan"):
		backend, why = "vulkan", "A Vulkan-capable GPU setup was found and the pack includes a Vulkan runtime."
	case contains(available, "cpu"):
		backend = "cpu"
		switch {
		case info.NvidiaSMI:
			why = "An NVIDIA graphics card was found, but the pack has no CUDA or Vulkan runtime for it, so the model will run on the CPU. Add a runtime with llm-pack add-runtime to use the card."
		case info.Vulkan:
			why = "A Vulkan library was found on this PC, but the pack has no Vulkan runtime, so the model will run on the CPU. Add one with llm-pack add-runtime to try the graphics card."
		default:
			why = "No NVIDIA card or Vulkan library was found on this PC, so the model will run on the CPU."
		}
	default:
		for _, a := range available {
			if a != "" {
				backend, why = a, fmt.Sprintf("The pack has no CPU runtime, so the only available runtime (%s) was selected.", a)
				break
			}
		}
	}

	if backend == "" {
		return Choice{Reason: fmt.Sprintf("The pack has no runtime for this system (%s/%s); add one with the pack tool.", info.OS, info.Arch)}
	}
	if backend == "cpu" {
		return Choice{Backend: "cpu", Reason: why}
	}

	vram := biggestVRAM(info)
	switch {
	case vram == 0:
		return Choice{Backend: backend, Reason: why + " GPU memory could not be measured, so no GPU layer count is requested and llama-server decides how much of the model goes to the card."}
	case vram >= needed(modelSize):
		return Choice{Backend: backend, GPULayers: -1, Reason: why + " The model fits in GPU memory, so everything runs on the GPU."}
	}
	return Choice{Backend: backend, Reason: why + " The model does not fit in GPU memory, so no GPU layer count is requested and llama-server decides how much of the model goes to the card."}
}

// needed returns modelSize plus 20% headroom for the KV cache.
func needed(modelSize int64) uint64 {
	if modelSize <= 0 {
		return 0
	}
	m := uint64(modelSize)
	return m + m/5
}

func biggestVRAM(info Info) uint64 {
	var best uint64
	for _, g := range info.GPUs {
		if g.VRAMBytes > best {
			best = g.VRAMBytes
		}
	}
	return best
}

// Fallbacks returns the backends to try, in order cuda, vulkan, cpu, starting
// at first and keeping only those in available. If cpu is available it is
// always last. An unknown first starts from the beginning of the order.
func Fallbacks(first string, available []string) []string {
	start := 0
	for i, b := range backendOrder {
		if b == first {
			start = i
		}
	}
	out := []string{}
	for _, b := range backendOrder[start:] {
		if contains(available, b) {
			out = append(out, b)
		}
	}
	return out
}
