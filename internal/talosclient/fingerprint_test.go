package talosclient

import (
	"strings"
	"testing"
)

func TestNormalizeAndVerifyFingerprint(t *testing.T) {
	bare := strings.Repeat("ab", 32)
	want := strings.TrimSuffix(strings.Repeat("AB:", 32), ":")

	got, err := NormalizeFingerprint("sha256:" + bare)
	if err != nil || got != want {
		t.Fatalf("NormalizeFingerprint = (%q, %v), want %q", got, err, want)
	}
	if err := VerifyFingerprint(want, bare); err != nil {
		t.Fatalf("VerifyFingerprint valid: %v", err)
	}
	if err := VerifyFingerprint(want, strings.Repeat("cd", 32)); err == nil {
		t.Fatal("mismatched fingerprint must fail")
	}
	if _, err := NormalizeFingerprint("not-hex"); err == nil {
		t.Fatal("invalid hex must fail")
	}
}

func TestVerifyInstallDisk(t *testing.T) {
	disks := []DiskInfo{
		{Device: "/dev/sda", Size: 100 << 30},
		{Device: "/dev/sr0", Size: 200 << 20, CDROM: true},
		{Device: "/dev/sdb", Size: 10 << 30, Readonly: true},
	}
	if err := VerifyInstallDisk(disks, "/dev/sda"); err != nil {
		t.Fatalf("valid disk rejected: %v", err)
	}
	if err := VerifyInstallDisk(disks, "/dev/sr0"); err == nil {
		t.Fatal("CD-ROM disk must be rejected")
	}
	if err := VerifyInstallDisk(disks, "/dev/sdb"); err == nil {
		t.Fatal("readonly disk must be rejected")
	}
	if err := VerifyInstallDisk(disks, "/dev/nvme0n1"); err == nil {
		t.Fatal("missing disk must be rejected")
	}
}
