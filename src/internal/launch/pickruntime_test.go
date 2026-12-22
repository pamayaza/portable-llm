package launch

import (
	"strings"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

func TestPickRuntimeWindowsBothProcessors(t *testing.T) {
	m := manifest.New()
	m.Runtimes = []manifest.Runtime{
		{OS: "windows", Arch: "amd64", Backend: "cpu", Path: "bin/windows/cpu"},
		{OS: "windows", Arch: "arm64", Backend: "cpu", Path: "bin/windows-arm64/cpu"},
	}
	for arch, want := range map[string]string{"amd64": "bin/windows/cpu", "arm64": "bin/windows-arm64/cpu"} {
		rt, err := pickRuntime(m, "windows", arch, "cpu")
		if err != nil || rt.Path != want {
			t.Errorf("%s: %+v, %v, want %s", arch, rt, err, want)
		}
	}
}

// A pack made before ARM runtimes could sit next to x64 ones keeps working on
// an ARM PC: it uses the x64 runtime, under emulation.
func TestPickRuntimeOldX64PackOnAnARMPC(t *testing.T) {
	m := manifest.New()
	m.Runtimes = []manifest.Runtime{{OS: "windows", Arch: "amd64", Backend: "cpu", Path: "bin/windows/cpu"}}
	rt, err := pickRuntime(m, "windows", "arm64", "cpu")
	if err != nil || rt.Arch != "amd64" {
		t.Errorf("got %+v, %v, want the x64 runtime", rt, err)
	}
	// Linux does not emulate x64 on ARM: the pack has no runtime there.
	l := manifest.New()
	l.Runtimes = []manifest.Runtime{{OS: "linux", Arch: "amd64", Backend: "cpu", Path: "bin/linux/cpu"}}
	if _, err := pickRuntime(l, "linux", "arm64", "cpu"); err == nil || !strings.Contains(err.Error(), "linux/arm64") {
		t.Errorf("linux arm64 with an x64 pack: err = %v", err)
	}
}
