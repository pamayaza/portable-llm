package drives

import "testing"

func TestParseMountsMarksReadOnly(t *testing.T) {
	got := parseMounts("/dev/sr0 /media/a/DVD iso9660 ro,nosuid 0 0\n/dev/sdb1 /media/a/USB exfat rw,errors=remount-ro 0 0\n")
	if len(got) != 2 || !got[0].ReadOnly || got[1].ReadOnly {
		t.Fatalf("mounts = %+v", got)
	}
}
