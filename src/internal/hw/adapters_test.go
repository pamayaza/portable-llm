package hw

import (
	"encoding/base64"
	"errors"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// enc encodes names the way the PowerShell query prints them.
func enc(names ...string) string {
	var b strings.Builder
	for _, n := range names {
		b.WriteString(base64.StdEncoding.EncodeToString([]byte(n)))
		b.WriteString("\r\n")
	}
	return b.String()
}

func TestParseAdapterNames(t *testing.T) {
	out := enc("Intel(R) Graphics", "NVIDIA GeForce RTX 5070 Ti Laptop GPU") + "\r\n" + enc("  AMD Radeon(TM) Graphics  ",
		"Microsoft Basic Display Adapter", "Microsoft Remote Display Adapter", "VMware SVGA 3D", "Microsoft Hyper-V Video")
	want := []string{"Intel(R) Graphics", "NVIDIA GeForce RTX 5070 Ti Laptop GPU", "AMD Radeon(TM) Graphics"}
	if got := parseAdapterNames(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("parseAdapterNames = %q, want %q", got, want)
	}
	if got := parseAdapterNames(""); len(got) != 0 {
		t.Fatalf("empty output gave %q", got)
	}
}

func TestParseAdapterNamesKeepsAccents(t *testing.T) {
	got := parseAdapterNames(enc("Tarjeta gráfica Ñandú"))
	want := []string{"Tarjeta gráfica Ñandú"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseAdapterNames = %q, want %q", got, want)
	}
}

func TestParseAdapterNamesSkipsUndecodableLines(t *testing.T) {
	out := "Intel(R) Graphics\r\n!!not base64!!\r\n" + enc("AMD Radeon(TM) Graphics") + "\xff\xfe\r\n"
	want := []string{"AMD Radeon(TM) Graphics"}
	if got := parseAdapterNames(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("parseAdapterNames = %q, want %q", got, want)
	}
}

func TestParseAdapterNamesFiltersSpanishGenericAdapter(t *testing.T) {
	if got := parseAdapterNames(enc("Adaptador de pantalla básico de Microsoft")); len(got) != 0 {
		t.Fatalf("generic Spanish adapter was kept: %q", got)
	}
}

// encFull encodes one adapter the way the real query prints it: name, maker and
// device id, each in base64, separated by semicolons.
func encFull(name, maker, deviceID string) string {
	e := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	return e(name) + ";" + e(maker) + ";" + e(deviceID) + "\r\n"
}

// The generic Windows driver has a different name in every language; its maker
// and device id are the same, so it is dropped whatever the language.
func TestParseAdapterNamesDropsGenericDriverInAnyLanguage(t *testing.T) {
	out := encFull("Intel(R) Graphics", "Intel Corporation", `PCI\VEN_8086&DEV_7D67&SUBSYS_803F17AA&REV_06\3&11583659&1&10`) +
		encFull("Adaptateur d'affichage de base Microsoft", "Microsoft", `ROOT\BASICDISPLAY\0000`) +
		encFull("Microsoft-Basisanzeigeadapter", "Microsoft", `ROOT\BASICDISPLAY\0000`) +
		encFull("Adattatore di visualizzazione di base Microsoft", "Microsoft", `ROOT\BASICDISPLAY\0000`) +
		encFull("Adaptador de vídeo básico da Microsoft", "", `ROOT\BASICRENDER\0000`) +
		encFull("Microsoft Hyper-V Video", "Microsoft Corporation", `VMBUS\{DA0A7802-E377-4AAC-8E77-0558EB1073F8}\5&1`) +
		encFull("Indirect Display Device", "Example Maker", `SWD\INDIRECTDISPLAY\0000`) +
		encFull("NVIDIA GeForce RTX 3060", "NVIDIA", `PCI\VEN_10DE&DEV_2504&SUBSYS_00000000&REV_A1\4&1`) +
		encFull("Qualcomm(R) Adreno(TM) X1-85 GPU", "Qualcomm Technologies Inc.", `ACPI\QCOM0E00\0`)
	want := []string{"Intel(R) Graphics", "NVIDIA GeForce RTX 3060", "Qualcomm(R) Adreno(TM) X1-85 GPU"}
	if got := parseAdapterNames(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("parseAdapterNames = %q, want %q", got, want)
	}
}

// TestWindowsAdapterQueryOnWindows runs the real query and checks that every
// line has the three fields and decodes.
func TestWindowsAdapterQueryOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("needs Windows PowerShell")
	}
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", windowsAdapterQuery).Output()
	if err != nil {
		t.Skipf("powershell or the adapter query is not available here: %v", err)
	}
	lines := 0
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lines++
		fields := strings.Split(line, ";")
		if len(fields) != 3 {
			t.Fatalf("line %q has %d fields, want 3", line, len(fields))
		}
		for _, f := range fields {
			if _, ok := decodeAdapterField(f); !ok {
				t.Fatalf("field %q of line %q does not decode", f, line)
			}
		}
	}
	if lines == 0 {
		t.Log("no display adapter reported on this machine")
	}
}

// TestPowerShellEncodingStepOnWindows runs the encoding expression used by the
// real query on a name with U+00E1 and decodes the result back.
func TestPowerShellEncodingStepOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("needs Windows PowerShell: the encoding step is a PowerShell expression")
	}
	// The accent is built with [char]0xE1 so the command line itself carries no
	// non-ASCII text.
	script := "[pscustomobject]@{ Name = 'Adaptador b' + [char]0xE1 + 'sico' } | ForEach-Object { " + adapterNameEncoding + " }"
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		t.Fatalf("powershell failed: %v", err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("output %q is not base64: %v", out, err)
	}
	if want := "Adaptador básico"; string(raw) != want {
		t.Fatalf("decoded %q, want %q", raw, want)
	}
}

func TestMergeAdapters(t *testing.T) {
	nvidia := GPU{Name: "NVIDIA GeForce RTX 5070 Ti Laptop GPU", Vendor: VendorNVIDIA, VRAMBytes: 12 << 30}
	got := mergeAdapters([]GPU{nvidia}, []string{"nvidia geforce rtx 5070 ti laptop gpu", "Intel(R) Graphics", "AMD Radeon(TM) Graphics", "Odd Card"})
	want := []GPU{
		nvidia, // kept as it was: measured memory is not replaced
		{Name: "Intel(R) Graphics", Vendor: VendorIntel},
		{Name: "AMD Radeon(TM) Graphics", Vendor: VendorAMD},
		{Name: "Odd Card", Vendor: VendorOther},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mergeAdapters = %+v, want %+v", got, want)
	}
}

func TestDetectListsOtherAdaptersOnWindows(t *testing.T) {
	p := fakeProbes("windows", "amd64", "", errors.New("no nvidia-smi"))
	p.Run = func(name string, args ...string) (string, error) {
		switch name {
		case "nvidia-smi":
			return "", errors.New("not found")
		case "powershell":
			return enc("AMD Radeon(TM) Graphics", "Microsoft Basic Display Adapter"), nil
		}
		return "", errors.New("unexpected command " + name)
	}
	got := Detect(p)
	if got.NvidiaSMI {
		t.Error("NvidiaSMI must stay false when nvidia-smi is absent")
	}
	want := []GPU{{Name: "AMD Radeon(TM) Graphics", Vendor: VendorAMD}}
	if !reflect.DeepEqual(got.GPUs, want) {
		t.Fatalf("GPUs = %+v, want %+v", got.GPUs, want)
	}
}

func TestDetectKeepsNvidiaMemoryAndIgnoresPowerShellFailure(t *testing.T) {
	p := fakeProbes("windows", "amd64", "NVIDIA GeForce RTX 3060, 12288\r\n", nil)
	got := Detect(p) // fakeProbes answers "unexpected command" for powershell
	if len(got.GPUs) != 1 || got.GPUs[0].VRAMBytes != 12288<<20 || !got.NvidiaSMI {
		t.Fatalf("a failing adapter query must not disturb the nvidia-smi result: %+v", got)
	}
}

func TestDetectDoesNotAskWindowsOnOtherSystems(t *testing.T) {
	p := fakeProbes("linux", "amd64", "", errors.New("no nvidia-smi"))
	asked := false
	p.Run = func(name string, args ...string) (string, error) {
		if name == "powershell" {
			asked = true
		}
		return "", errors.New("not found")
	}
	Detect(p)
	if asked {
		t.Fatal("powershell must only be used on Windows")
	}
}
