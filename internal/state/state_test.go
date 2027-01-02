package state

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AessemOps/Naslos-Installer/internal/config"
)

func TestLoadMissingReturnsNil(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if s != nil {
		t.Fatalf("want nil state for a missing file, got %+v", s)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	in := config.Input{NodeIP: "192.168.1.117", Domain: "naslos.local", AdminUser: "admin"}
	s := New(in, "0.1.0")
	s.SetStep("talos", Done, "bootstrapped")

	path := filepath.Join(t.TempDir(), "sub", "state.json")
	if err := s.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("state file mode = %o, want 600", perm)
	}

	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.PackVersion != "0.1.0" || got.Input.NodeIP != "192.168.1.117" {
		t.Fatalf("unexpected state: %+v", got)
	}
	if !got.StepDone("talos") {
		t.Fatal("talos step should be done")
	}
	if got.StepDone("helm") {
		t.Fatal("helm step should not be done")
	}
}

func TestLoadRejectsWrongVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte(`{"version":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("want version error")
	}
}

func TestPasswordIsNeverPersisted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := New(config.Input{NodeIP: "10.0.0.1", AdminPassword: "Correct1"}, "0.1.0")
	if err := s.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Correct1") || strings.Contains(strings.ToLower(string(raw)), "adminpassword") {
		t.Fatalf("the administrator password was persisted:\n%s", raw)
	}
}

func TestLoadScrubsALegacyPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	legacy := `{"version":1,"input":{"NodeIP":"10.0.0.1","AdminPassword":"Correct1"},"createdAt":"2026-01-01T00:00:00Z"}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Correct1") {
		t.Fatalf("a legacy password was not scrubbed:\n%s", raw)
	}
}

func TestLockIsExclusive(t *testing.T) {
	dir := t.TempDir()
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatalf("first Lock: %v", err)
	}
	if _, err := Lock(dir); err == nil {
		t.Fatal("a second engine acquired the same state directory")
	}
	unlock()
	unlock2, err := Lock(dir)
	if err != nil {
		t.Fatalf("Lock after release: %v", err)
	}
	unlock2()
}

func TestLockReclaimsDeadPIDImmediately(t *testing.T) {
	// Spawn a short-lived child process and wait for it to exit so we have a
	// guaranteed-dead PID on this host.
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatalf("spawning short-lived helper: %v", err)
	}
	deadPID := cmd.Process.Pid

	dir := t.TempDir()
	lockPath := filepath.Join(dir, ".lock")
	if err := os.WriteFile(lockPath, []byte(fmt.Sprintf("%d\n", deadPID)), 0o600); err != nil {
		t.Fatal(err)
	}

	unlock, err := Lock(dir)
	if err != nil {
		t.Fatalf("Lock did not reclaim stale lock for dead PID %d: %v", deadPID, err)
	}
	defer unlock()

	raw, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("reading reclaimed lock: %v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != fmt.Sprintf("%d", os.Getpid()) {
		t.Fatalf("reclaimed lock PID = %q, want %d", got, os.Getpid())
	}
}

func TestLockConcurrentStaleReclamationIsExclusive(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatalf("spawning short-lived helper: %v", err)
	}
	deadPID := cmd.Process.Pid

	dir := t.TempDir()
	lockPath := filepath.Join(dir, ".lock")
	if err := os.WriteFile(lockPath, []byte(fmt.Sprintf("%d\n", deadPID)), 0o600); err != nil {
		t.Fatal(err)
	}

	const workers = 8
	start := make(chan struct{})
	var acquired atomic.Int32
	var unlocks []func()
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			unlock, err := Lock(dir)
			if err == nil {
				acquired.Add(1)
				mu.Lock()
				unlocks = append(unlocks, unlock)
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	for _, u := range unlocks {
		u()
	}
	if got := acquired.Load(); got != 1 {
		t.Fatalf("concurrent stale lock reclaims succeeded = %d, want exactly 1", got)
	}
}

func TestLockRespectsRecentUnparseableAndReclaimsOldLock(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, ".lock")
	if err := os.WriteFile(lockPath, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(dir); err == nil {
		t.Fatal("a brand-new empty lock must not be reclaimed immediately")
	}

	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatalf("Lock did not reclaim >24h lock: %v", err)
	}
	unlock()
}

func TestArchiveMovesTheStateAside(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"state.json", "talosconfig", "kubeconfig", "talos-secrets.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backup, err := Archive(dir)
	if err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if backup == "" {
		t.Fatal("Archive returned no backup directory")
	}
	for _, name := range []string{"state.json", "talosconfig", "kubeconfig", "talos-secrets.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s still exists in the live state directory", name)
		}
		if _, err := os.Stat(filepath.Join(backup, name)); err != nil {
			t.Fatalf("%s was not moved into the backup: %v", name, err)
		}
	}
	// Nothing left to move: a second call is a no-op, not an error.
	again, err := Archive(dir)
	if err != nil {
		t.Fatalf("second Archive: %v", err)
	}
	if again != "" {
		t.Fatalf("second Archive created %q", again)
	}
}
