package archive

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildEncryptedAndDecryptRoundTrip(t *testing.T) {
	stateDir := t.TempDir()
	outDir := t.TempDir()
	for _, m := range stateMembers {
		if err := os.WriteFile(filepath.Join(stateDir, m), []byte("data-"+m), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	encPath, err := Build(Options{
		Dir:           outDir,
		StateDir:      stateDir,
		Domain:        "example.local",
		AdminUser:     "admin",
		LoginURL:      "https://example.local",
		NaslosVersion: "1.0.0",
		TalosVersion:  "v1.15.0",
		Passphrase:    "correct-horse-battery-staple",
	})
	if err != nil {
		t.Fatalf("Build encrypted: %v", err)
	}
	if !strings.HasSuffix(encPath, ".zip.enc") {
		t.Fatalf("expected .zip.enc suffix, got %q", encPath)
	}
	raw, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("data-kubeconfig")) {
		t.Fatal("encrypted recovery archive leaked plaintext member content")
	}

	if _, err := DecryptBytes(raw, "wrong-passphrase"); err == nil {
		t.Fatal("wrong passphrase must fail decryption")
	}
	plain, err := DecryptBytes(raw, "correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("DecryptBytes valid: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(plain), int64(len(plain)))
	if err != nil {
		t.Fatalf("decrypted bytes are not a valid ZIP: %v", err)
	}
	if len(zr.File) < len(stateMembers) {
		t.Fatalf("unexpected ZIP entry count: %d", len(zr.File))
	}
}
