package pack

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckFits(t *testing.T) {
	const gib = int64(1) << 30
	cases := []struct {
		name   string
		fsType string
		size   int64
		fails  bool
	}{
		{"FAT32 too big", "FAT32", 5 * gib, true},
		{"FAT too big", "FAT", 4 * gib, true},
		{"FAT32 small enough", "FAT32", 4*gib - 1, false},
		{"exFAT big", "exFAT", 50 * gib, false},
		{"NTFS big", "NTFS", 50 * gib, false},
		{"unknown big", "", 50 * gib, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setFS(t, c.fsType, 4*gib-1)
			err := CheckFits(t.TempDir(), c.size)
			if c.fails {
				if err == nil || !strings.Contains(err.Error(), "exFAT or NTFS") {
					t.Fatalf("want a FAT32 error, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestCheckFitsUsesTheNearestExistingParent(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "models", "deeper")
	var asked string
	old, oldLimit := fsTypeOf, maxFAT32FileSize
	fsTypeOf = func(p string) string { asked = p; return "FAT32" }
	maxFAT32FileSize = 100
	t.Cleanup(func() { fsTypeOf, maxFAT32FileSize = old, oldLimit })

	if err := CheckFits(missing, 101); err == nil {
		t.Fatal("expected an error")
	}
	if asked != root {
		t.Errorf("asked about %q, want %q", asked, root)
	}
}

func TestCheckFitsMatchesAddModelMessage(t *testing.T) {
	setFS(t, "FAT32", 10)
	err := CheckFits(t.TempDir(), 11)
	if err == nil || !strings.Contains(err.Error(), "the model is 11 bytes, but the pack folder is on a FAT32 drive") {
		t.Fatalf("message: %v", err)
	}
}
