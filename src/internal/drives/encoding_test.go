package drives

import (
	"strings"
	"testing"
)

func TestWindowsQueryForcesUTF8Output(t *testing.T) {
	const prefix = "[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding $false;"
	if !strings.HasPrefix(windowsQuery, prefix) {
		t.Fatalf("the query must start by asking PowerShell for UTF-8 output, otherwise accented labels are corrupted: %q", windowsQuery)
	}
}

func TestParseWindowsVolumesKeepsAccentedLabels(t *testing.T) {
	label := "M" + string(rune(0xda)) + "SICA a" + string(rune(0xf1)) + "o"
	out := `[{"DriveLetter":"E","FileSystemLabel":"` + label + `","FileSystem":"exFAT","DriveType":"Removable","Size":1000,"SizeRemaining":500}]`
	got, err := parseWindowsVolumes(out, "C:")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Label != label {
		t.Fatalf("label = %+v, want %q", got, label)
	}
	if strings.ContainsRune(got[0].Label, '�') {
		t.Fatal("the label contains the replacement character")
	}
}
