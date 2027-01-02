package doctor

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"

	"github.com/AessemOps/Naslos-Installer/internal/archive"
)

func TestInspectPlaintextAndEncryptedRecoveryArchives(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	for _, f := range []struct{ name, body string }{
		{"talosconfig", "context: naslos\n"},
		{"kubeconfig", "apiVersion: v1\n"},
		{"controlplane.yaml", "version: v1alpha1\n"},
		{"talos-secrets.json", "{}\n"},
	} {
		if err := os.WriteFile(filepath.Join(stateDir, f.name), []byte(f.body), 0o600); err != nil {
			t.Fatalf("write %s: %v", f.name, err)
		}
	}

	opts := archive.Options{
		Dir:           filepath.Join(dir, "out"),
		StateDir:      stateDir,
		Domain:        "naslos.example.com",
		AdminUser:     "admin",
		LoginURL:      "https://naslos.example.com/authelia",
		NaslosVersion: "1.0.0",
		TalosVersion:  "v1.14.5",
		SchematicID:   "abc123",
		ISOURL:        "https://factory.talos.dev/image/abc123/v1.14.5/metal-amd64.iso",
	}
	plainPath, err := archive.Build(opts)
	if err != nil {
		t.Fatalf("Write plaintext: %v", err)
	}
	rep, err := Inspect(plainPath, "")
	if err != nil {
		t.Fatalf("Inspect plaintext: %v", err)
	}
	if !rep.Valid || rep.Encrypted || !rep.HasTalos || !rep.HasKube || !rep.HasIsoInfo {
		t.Fatalf("unexpected plaintext report: %+v", rep)
	}

	opts.Dir = filepath.Join(dir, "enc")
	opts.Passphrase = "Correct-Horse-Battery-99!"
	encPath, err := archive.Build(opts)
	if err != nil {
		t.Fatalf("Write encrypted: %v", err)
	}
	if _, err := Inspect(encPath, ""); err == nil {
		t.Fatal("expected error when passphrase is missing for encrypted archive")
	}
	encRep, err := Inspect(encPath, opts.Passphrase)
	if err != nil {
		t.Fatalf("Inspect encrypted: %v", err)
	}
	if !encRep.Valid || !encRep.Encrypted || !encRep.HasTalos || !encRep.HasKube {
		t.Fatalf("unexpected encrypted report: %+v", encRep)
	}
}

func TestInspectRejectsEmptyOrMissingMembers(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bad.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for _, m := range []struct{ name, body string }{
		{"talosconfig", ""},
		{"kubeconfig", "apiVersion: v1\n"},
	} {
		w, err := zw.Create(m.name)
		if err != nil {
			t.Fatalf("zip create %s: %v", m.name, err)
		}
		if _, err := w.Write([]byte(m.body)); err != nil {
			t.Fatalf("zip write %s: %v", m.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	_ = f.Close()

	rep, err := Inspect(zipPath, "")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if rep.Valid || rep.HasTalos || rep.HasIsoInfo || !rep.HasKube {
		t.Fatalf("expected invalid report for empty talosconfig and missing ISO.md: %+v", rep)
	}
}
