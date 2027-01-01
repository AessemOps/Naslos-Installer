package installpack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

const (
	testTalos     = "v1.14.1"
	testSchematic = "4dd8e3a8b6203d3c14f049da8db4d3bb0d6d3e70c5e89dfcc1e709e81914f63c"
)

func testPack(t *testing.T, mutate func(*Metadata, map[string][]byte)) fstest.MapFS {
	t.Helper()
	members := map[string][]byte{
		"machine-config/naslos-installer.yaml.tmpl": []byte("apiVersion: v1alpha1\nkind: KubeNodeConfig\nsubnet: \"{{NODE_SUBNET}}\"\ndisk: \"{{INSTALL_DISK}}\"\ninterface: \"{{INTERFACE}}\"\n"),
		"schematic/naslos.yaml":                     []byte("customization: {}\n"),
		"charts/naslos/Chart.yaml":                  []byte("apiVersion: v2\nname: naslos\n"),
	}
	checksums := map[string]string{}
	for rel, data := range members {
		sum := sha256.Sum256(data)
		checksums[rel] = hex.EncodeToString(sum[:])
	}
	meta := Metadata{
		Name:            PackName,
		FormatVersion:   FormatVersion,
		NaslosVersion:   "0.1.0",
		ChartVersion:    "0.1.0",
		TalosVersion:    testTalos,
		SchematicID:     testSchematic,
		ISOUrls:         map[string]string{"metal-amd64": "https://example/iso"},
		Checksums:       checksums,
		ChartAppVersion: "0.1.0",
	}
	if mutate != nil {
		mutate(&meta, members)
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	fsys := fstest.MapFS{"metadata.json": &fstest.MapFile{Data: raw}}
	for rel, data := range members {
		fsys[rel] = &fstest.MapFile{Data: data}
	}
	return fsys
}

func TestLoadRejectsMissingMetadata(t *testing.T) {
	_, err := Load(fstest.MapFS{}, "", "")
	if err == nil || !strings.Contains(err.Error(), "metadata.json") {
		t.Fatalf("want missing metadata error, got %v", err)
	}
}

func TestLoadAcceptsValidPack(t *testing.T) {
	p, err := Load(testPack(t, nil), testTalos, testSchematic)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := p.Metadata().ISOURL(); got != "https://example/iso" {
		t.Fatalf("ISOURL = %q", got)
	}
}

func TestLoadRefusesVersionSkew(t *testing.T) {
	fsys := testPack(t, nil)
	if _, err := Load(fsys, "v9.9.9", testSchematic); err == nil {
		t.Fatal("want talosVersion mismatch error")
	}
	if _, err := Load(fsys, testTalos, "deadbeef"); err == nil {
		t.Fatal("want schematicId mismatch error")
	}
}

func TestLoadRefusesUnknownFormat(t *testing.T) {
	fsys := testPack(t, func(m *Metadata, _ map[string][]byte) { m.FormatVersion = 99 })
	if _, err := Load(fsys, "", ""); err == nil || !strings.Contains(err.Error(), "formatVersion") {
		t.Fatalf("want formatVersion error, got %v", err)
	}
}

func TestVerifyDetectsTampering(t *testing.T) {
	fsys := testPack(t, nil)
	p, err := Load(fsys, "", "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := p.Verify(); err != nil {
		t.Fatalf("Verify clean pack: %v", err)
	}
	fsys["schematic/naslos.yaml"].Data = []byte("customization: {tampered: true}\n")
	if err := p.Verify(); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("want checksum mismatch, got %v", err)
	}
}

func TestRenderMachineConfig(t *testing.T) {
	p, err := Load(testPack(t, nil), "", "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	out, err := p.RenderMachineConfig(map[string]string{
		"NODE_SUBNET":  "192.168.1.0/24",
		"INSTALL_DISK": "/dev/vda",
		"INTERFACE":    "ens3",
	})
	if err != nil {
		t.Fatalf("RenderMachineConfig: %v", err)
	}
	if !strings.Contains(string(out), "192.168.1.0/24") || strings.Contains(string(out), "{{") {
		t.Fatalf("unexpected render: %s", out)
	}
	if _, err := p.RenderMachineConfig(map[string]string{"NODE_SUBNET": "x"}); err == nil {
		t.Fatal("want unresolved placeholder error")
	}
}

func TestExtract(t *testing.T) {
	p, err := Load(testPack(t, nil), "", "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	dst := t.TempDir()
	if err := p.Extract(dst); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	for _, rel := range []string{"machine-config/naslos-installer.yaml.tmpl", "schematic/naslos.yaml", "charts/naslos/Chart.yaml"} {
		if _, err := os.Stat(filepath.Join(dst, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing extracted %s: %v", rel, err)
		}
	}
}

func TestISOSha256FieldAcceptsStringOrMap(t *testing.T) {
	fsys1 := testPack(t, nil)
	// Inject a string isoSha256.
	var raw1 map[string]any
	if err := json.Unmarshal(fsys1["metadata.json"].Data, &raw1); err != nil {
		t.Fatal(err)
	}
	raw1["isoSha256"] = "abcdef123456"
	b1, _ := json.Marshal(raw1)
	fsys1["metadata.json"].Data = b1
	p1, err := Load(fsys1, testTalos, testSchematic)
	if err != nil {
		t.Fatalf("Load string isoSha256: %v", err)
	}
	if got := p1.Metadata().ISOSha256Hex(); got != "abcdef123456" {
		t.Fatalf("ISOSha256Hex = %q, want abcdef123456", got)
	}

	// Inject a per-arch map isoSha256.
	fsys2 := testPack(t, nil)
	var raw2 map[string]any
	if err := json.Unmarshal(fsys2["metadata.json"].Data, &raw2); err != nil {
		t.Fatal(err)
	}
	raw2["isoSha256"] = map[string]string{"metal-amd64": "fedcba654321"}
	b2, _ := json.Marshal(raw2)
	fsys2["metadata.json"].Data = b2
	p2, err := Load(fsys2, testTalos, testSchematic)
	if err != nil {
		t.Fatalf("Load map isoSha256: %v", err)
	}
	if got := p2.Metadata().ISOSha256Hex(); got != "fedcba654321" {
		t.Fatalf("ISOSha256Hex = %q, want fedcba654321", got)
	}
}

func TestAnUnlistedMemberIsRefused(t *testing.T) {
	fsys := testPack(t, func(_ *Metadata, members map[string][]byte) {
		// Added after the checksums were computed: a chart hook that Extract
		// would write and Helm would run.
		members["templates/hook.yaml"] = []byte("kind: Job\n")
	})
	p, err := Load(fsys, testTalos, testSchematic)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := p.Verify(); err == nil ||
		!strings.Contains(err.Error(), "not listed in metadata.checksums") {
		t.Fatalf("want an unlisted-member error, got %v", err)
	}
}

func TestASymlinkedMemberIsRefused(t *testing.T) {
	fsys := testPack(t, nil)
	dir := t.TempDir()
	for name, file := range fsys {
		target := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, file.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "leak.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	p, err := Load(os.DirFS(dir), testTalos, testSchematic)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := p.Verify(); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("want a symlink error, got %v", err)
	}
}

func TestChartVersionLess(t *testing.T) {
	cases := []struct {
		deployed, pack string
		want           bool
	}{
		{"0.2.6", "0.3.0", true},
		{"0.3.0", "0.3.0", false},
		{"0.3.1", "0.3.0", false},
		{"", "0.3.0", true},
		{"not-a-version", "0.3.0", true},
		{"0.3.0", "not-a-version", false},
		{"v0.2.6", "v0.3.0", true},
	}
	for _, tc := range cases {
		if got := ChartVersionLess(tc.deployed, tc.pack); got != tc.want {
			t.Errorf("ChartVersionLess(%q, %q) = %v, want %v", tc.deployed, tc.pack, got, tc.want)
		}
	}
}
