package hw

import (
	"strings"
	"testing"
)

// The reason shown to the user must say what is really missing: a graphics
// card that was found but has no runtime in the pack is not "no GPU".
func TestChooseCPUReasonSaysWhatIsMissing(t *testing.T) {
	cases := []struct {
		name string
		info Info
		want []string
		not  []string
	}{
		{
			name: "NVIDIA card found, pack has only CPU",
			info: Info{NvidiaSMI: true, GPUs: []GPU{{Name: "Test GPU", Vendor: VendorNVIDIA, VRAMBytes: 8 << 30}}},
			want: []string{"NVIDIA graphics card was found", "no CUDA or Vulkan runtime", "add-runtime"},
			not:  []string{"No NVIDIA card"},
		},
		{
			name: "Vulkan library found, pack has only CPU",
			info: Info{Vulkan: true},
			want: []string{"Vulkan library was found", "no Vulkan runtime", "add-runtime"},
			not:  []string{"No NVIDIA card"},
		},
		{
			name: "nothing found",
			info: Info{},
			want: []string{"No NVIDIA card or Vulkan library was found"},
			not:  []string{"add-runtime"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Choose(c.info, []string{"cpu"}, 1<<30)
			if got.Backend != "cpu" {
				t.Fatalf("backend = %q, want cpu", got.Backend)
			}
			for _, w := range c.want {
				if !strings.Contains(got.Reason, w) {
					t.Errorf("reason %q does not mention %q", got.Reason, w)
				}
			}
			for _, n := range c.not {
				if strings.Contains(got.Reason, n) {
					t.Errorf("reason %q must not mention %q", got.Reason, n)
				}
			}
		})
	}
}

// With no layer count the launcher sends no --n-gpu-layers, so the reason must
// not promise that the model runs on the CPU: llama-server decides.
func TestChooseReasonDoesNotPromiseCPUWhenTheModelDoesNotFit(t *testing.T) {
	gpu := Info{NvidiaSMI: true, GPUs: []GPU{{Name: "Test GPU", Vendor: VendorNVIDIA, VRAMBytes: 4 << 30}}}
	unknown := Info{Vulkan: true}
	for name, info := range map[string]Info{"does not fit": gpu, "memory unknown": unknown} {
		t.Run(name, func(t *testing.T) {
			got := Choose(info, []string{"cpu", "cuda", "vulkan"}, 10<<30)
			if got.GPULayers != 0 || got.Backend == "cpu" {
				t.Fatalf("got %+v, want a GPU backend with 0 layers", got)
			}
			for _, w := range []string{"no GPU layer count is requested", "llama-server decides"} {
				if !strings.Contains(got.Reason, w) {
					t.Errorf("reason %q does not mention %q", got.Reason, w)
				}
			}
			for _, n := range []string{"run on CPU", "partial offload"} {
				if strings.Contains(got.Reason, n) {
					t.Errorf("reason %q must not say %q", got.Reason, n)
				}
			}
		})
	}
}
