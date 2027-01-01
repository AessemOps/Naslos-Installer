package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AessemOps/Naslos-Installer/internal/config"
	"github.com/AessemOps/Naslos-Installer/internal/preflight"
	"github.com/AessemOps/Naslos-Installer/internal/state"
)

const testSchematic = "4dd8e3a8b6203d3c14f049da8db4d3bb0d6d3e70c5e89dfcc1e709e81914f63c"

func writePack(t *testing.T, talosVersion string) string {
	t.Helper()
	dir := t.TempDir()
	members := map[string]string{
		"machine-config/naslos-installer.yaml.tmpl": "# node subnet {{NODE_SUBNET}}\nmachine:\n  install:\n    disk: \"{{INSTALL_DISK}}\"\n---\napiVersion: v1alpha1\nkind: KubeFlannelCNIConfig\n$patch: delete\n",
		"schematic/naslos.yaml":                     "customization: {}\n",
	}
	checksums := map[string]string{}
	for rel, data := range members {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(data))
		checksums[rel] = hex.EncodeToString(sum[:])
	}
	meta := map[string]any{
		"name":          "naslos-install-pack",
		"formatVersion": 1,
		"naslosVersion": "0.1.0",
		"talosVersion":  talosVersion,
		"schematicId":   testSchematic,
		"isoUrls":       map[string]string{"metal-amd64": "https://example/iso"},
		"checksums":     checksums,
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func lastEvent(t *testing.T, out string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) == 0 {
		t.Fatal("no output")
	}
	var ev map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &ev); err != nil {
		t.Fatalf("last line is not JSON: %v (%q)", err, lines[len(lines)-1])
	}
	return ev
}

func TestDryRunCompletes(t *testing.T) {
	t.Setenv("NASLOS_ADMIN_PASSWORD", "Correct1")
	dir := writePack(t, ExpectedTalosVersion)
	var buf bytes.Buffer
	err := run([]string{
		"--node-ip", "192.168.1.117", "--domain", "naslos.local",
		"--admin-user", "admin",
		"--install-disk", "/dev/vda", "--dry-run", "--pack-dir", dir, "--state-dir", t.TempDir(),
	}, &buf)
	if err != nil {
		t.Fatalf("dry-run: %v\n%s", err, buf.String())
	}
	ev := lastEvent(t, buf.String())
	if ev["step"] != "done" || ev["status"] != "ok" {
		t.Fatalf("want done/ok, got %v", ev)
	}
}

func TestDryRunWritesMachineConfig(t *testing.T) {
	t.Setenv("NASLOS_ADMIN_PASSWORD", "Correct1")
	dir := writePack(t, ExpectedTalosVersion)
	stateDir := t.TempDir()
	var buf bytes.Buffer
	if err := run([]string{
		"--node-ip", "192.168.1.117", "--domain", "naslos.local",
		"--admin-user", "admin",
		"--install-disk", "/dev/vda", "--dry-run", "--pack-dir", dir, "--state-dir", stateDir,
	}, &buf); err != nil {
		t.Fatalf("run: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, "machine-config.yaml"))
	if err != nil {
		t.Fatalf("machine config not written: %v", err)
	}
	if !strings.Contains(string(raw), "192.168.1.0/24") || strings.Contains(string(raw), "{{") {
		t.Fatalf("unexpected machine config: %s", raw)
	}
}

func TestInvalidInputFailsBeforeNode(t *testing.T) {
	t.Setenv("NASLOS_ADMIN_PASSWORD", "Correct1")
	var buf bytes.Buffer
	err := run([]string{
		"--node-ip", "not-an-ip", "--domain", "naslos.local",
		"--admin-user", "admin",
		"--install-disk", "/dev/vda", "--dry-run", "--state-dir", t.TempDir(),
	}, &buf)
	if err == nil {
		t.Fatal("want validation error")
	}
	ev := lastEvent(t, buf.String())
	if ev["error"] == nil {
		t.Fatalf("want an error event, got %v", ev)
	}
}

func TestPackVersionSkewRefused(t *testing.T) {
	t.Setenv("NASLOS_ADMIN_PASSWORD", "Correct1")
	dir := writePack(t, "v9.9.9")
	var buf bytes.Buffer
	err := run([]string{
		"--node-ip", "192.168.1.117", "--domain", "naslos.local",
		"--admin-user", "admin",
		"--install-disk", "/dev/vda", "--dry-run", "--pack-dir", dir, "--state-dir", t.TempDir(),
	}, &buf)
	if err == nil || !strings.Contains(err.Error(), "talosVersion") {
		t.Fatalf("want version skew error, got %v", err)
	}
}

func TestParseReadsThePasswordFromEnv(t *testing.T) {
	t.Setenv("NASLOS_ADMIN_PASSWORD", "Correct1")
	opts, err := parse([]string{
		"--node-ip", "10.0.0.1",
		"--domain", "naslos.local",
		"--admin-user", "admin",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.input.AdminPassword != "Correct1" {
		t.Fatalf("password = %q", opts.input.AdminPassword)
	}
	if _, still := os.LookupEnv("NASLOS_ADMIN_PASSWORD"); still {
		t.Fatal("the password env var must be unset after it is read")
	}
}

func TestParseRejectsTheRemovedArgvPassword(t *testing.T) {
	_, err := parse([]string{
		"--node-ip", "10.0.0.1",
		"--domain", "naslos.local",
		"--admin-user", "admin",
		"--admin-password", "Correct1",
	})
	if err == nil || !strings.Contains(err.Error(), "removed") {
		t.Fatalf("want a removed-flag error, got %v", err)
	}
}

func TestParseReadsThePasswordFromStdin(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old }()
	go func() {
		_, _ = w.WriteString("Correct1\n")
		_ = w.Close()
	}()

	opts, err := parse([]string{
		"--node-ip", "10.0.0.1",
		"--domain", "naslos.local",
		"--admin-user", "admin",
		"--admin-password-stdin",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.input.AdminPassword != "Correct1" {
		t.Fatalf("password = %q", opts.input.AdminPassword)
	}
}

func TestResumeDecision(t *testing.T) {
	t.Setenv("NASLOS_ADMIN_PASSWORD", "Correct1")
	in := config.Input{NodeIP: "192.168.1.117", Domain: "naslos.local", AdminUser: "admin", AdminPassword: "Correct1"}

	if err := resumeDecision(true, nil, preflight.Installed); err == nil {
		t.Fatal("resume without a state file must fail")
	}

	fresh := state.New(in, "0.2.3")
	fresh.SetStep("pack", state.Done, "")
	if err := resumeDecision(true, fresh, preflight.Installed); err == nil {
		t.Fatal("resume before the Talos config must fail")
	}

	installed := state.New(in, "0.2.3")
	installed.SetStep("talos-config", state.Done, "")
	installed.SetStep("bootstrap", state.Done, "")

	if err := resumeDecision(true, installed, preflight.Installed); err != nil {
		t.Fatalf("a completed state on an installed node must resume: %v", err)
	}
	if err := resumeDecision(false, installed, preflight.Installed); err == nil {
		t.Fatal("a plain re-run of an installed state must ask for --resume")
	}

	// The bug this fixes: the node is in maintenance but the state says the
	// install completed. That is a reinstall, not a resume, and must say so.
	for _, resume := range []bool{false, true} {
		err := resumeDecision(resume, installed, preflight.Maintenance)
		if err == nil || !strings.Contains(err.Error(), "--reinstall") {
			t.Fatalf("resume=%v: want a --reinstall hint, got %v", resume, err)
		}
	}

	// A fresh/partial state on a maintenance node is a normal install.
	if err := resumeDecision(false, fresh, preflight.Maintenance); err != nil {
		t.Fatalf("a partial state in maintenance must install: %v", err)
	}
}

func TestValidateInstallDisk(t *testing.T) {
	for _, bad := range []string{"", "/dev/", "sda", "/dev/sda;rm -rf /", "/dev/../etc/passwd", "/dev/sd a", " /dev/sda"} {
		if err := validateInstallDisk(bad); err == nil {
			t.Fatalf("install disk %q must be refused", bad)
		}
	}
	for _, ok := range []string{"/dev/vda", "/dev/nvme0n1", "/dev/disk/by-id/ata-FOO"} {
		if err := validateInstallDisk(ok); err != nil {
			t.Fatalf("install disk %q: %v", ok, err)
		}
	}
}

func TestNonDryRunRequiresAWipeConfirmation(t *testing.T) {
	dir := writePack(t, ExpectedTalosVersion)
	t.Setenv("NASLOS_ADMIN_PASSWORD", "Correct1")
	var buf bytes.Buffer
	err := run([]string{
		"--node-ip", "192.168.1.117", "--domain", "naslos.local",
		"--admin-user", "admin",
		"--install-disk", "/dev/vda",
		"--pack-dir", dir, "--state-dir", t.TempDir(),
	}, &buf)
	if err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("want a confirmation error, got %v", err)
	}

	t.Setenv("NASLOS_ADMIN_PASSWORD", "Correct1")
	var buf2 bytes.Buffer
	err = run([]string{
		"--node-ip", "192.168.1.117", "--domain", "naslos.local",
		"--admin-user", "admin",
		"--install-disk", "/dev/vda", "--confirm-wipe", "/dev/sdb",
		"--pack-dir", dir, "--state-dir", t.TempDir(),
	}, &buf2)
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("want a mismatch error, got %v", err)
	}
}

func TestPackVerifyFailureDoesNotEmitVerifiedStep(t *testing.T) {
	t.Setenv("NASLOS_ADMIN_PASSWORD", "Correct1")
	dir := writePack(t, ExpectedTalosVersion)
	// Tamper with a pack member after checksums were written.
	if err := os.WriteFile(filepath.Join(dir, "schematic/naslos.yaml"), []byte("tampered: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	err := run([]string{
		"--node-ip", "192.0.2.10", "--domain", "example.local",
		"--admin-user", "admin",
		"--install-disk", "/dev/vda", "--dry-run", "--pack-dir", dir, "--state-dir", t.TempDir(),
	}, &buf)
	if err == nil || !strings.Contains(err.Error(), "checksum verification failed") {
		t.Fatalf("want checksum verification error, got %v", err)
	}
	if strings.Contains(buf.String(), "Install pack verified") {
		t.Fatalf("emitted 'Install pack verified' before Verify succeeded:\n%s", buf.String())
	}
}

func TestResumeWithoutStateFileFailsCleanly(t *testing.T) {
	t.Setenv("NASLOS_ADMIN_PASSWORD", "Correct1")
	dir := writePack(t, ExpectedTalosVersion)
	var buf bytes.Buffer
	err := run([]string{
		"--node-ip", "192.0.2.10", "--domain", "example.local",
		"--admin-user", "admin",
		"--install-disk", "/dev/vda", "--confirm-wipe", "/dev/vda",
		"--resume", "--pack-dir", dir, "--state-dir", t.TempDir(),
	}, &buf)
	if err == nil || !strings.Contains(err.Error(), "cannot resume") {
		t.Fatalf("want cannot resume error, got %v", err)
	}
}

func TestPackInfoFlagReadsPackMetadata(t *testing.T) {
	dir := writePack(t, "v1.14.9")
	var buf bytes.Buffer
	if err := run([]string{"--pack-info", "--pack-dir", dir}, &buf); err != nil {
		t.Fatalf("--pack-info: %v", err)
	}
	var info packInfoPayload
	if err := json.Unmarshal(buf.Bytes(), &info); err != nil {
		t.Fatalf("invalid JSON from --pack-info: %v (%q)", err, buf.String())
	}
	if info.Version != "0.1.0" || info.TalosVersion != "v1.14.9" || info.SchematicID != testSchematic {
		t.Fatalf("unexpected pack info: %+v", info)
	}
	if info.ISOURL != "https://example/iso" {
		t.Fatalf("isoUrl = %q, want https://example/iso", info.ISOURL)
	}
	if info.Embedded {
		t.Fatal("expected embedded=false for --pack-dir")
	}
}

func TestPackInfoFlagFallsBackWhenPackMissing(t *testing.T) {
	var buf bytes.Buffer
	if err := run([]string{"--pack-info", "--pack-dir", t.TempDir()}, &buf); err != nil {
		t.Fatalf("--pack-info fallback: %v", err)
	}
	var info packInfoPayload
	if err := json.Unmarshal(buf.Bytes(), &info); err != nil {
		t.Fatalf("invalid JSON from --pack-info fallback: %v (%q)", err, buf.String())
	}
	if info.TalosVersion != ExpectedTalosVersion || info.SchematicID != ExpectedSchematicID {
		t.Fatalf("unexpected fallback pack info: %+v", info)
	}
	if !strings.Contains(info.ISOURL, ExpectedSchematicID) || !strings.Contains(info.ISOURL, ExpectedTalosVersion) {
		t.Fatalf("fallback isoUrl missing expected coordinates: %q", info.ISOURL)
	}
}
