// Package installpack loads and verifies a Naslos install pack.
//
// A pack is the versioned artifact published by the Naslos-Linux release CI
// (see docs/installer-contract.md). This package parses metadata.json, verifies
// every member's sha256, renders the parameterised machine-config template, and
// can extract the whole pack to a directory for the Helm loader.
package installpack

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// embedPackPubkey holds an optional build-time Ed25519 public key (32-byte raw
// key in base64 or hex) injected via -ldflags. When empty, ConfiguredPackPubkey
// falls back to the PACK_PUBKEY environment variable.
var embedPackPubkey = ""

// PackSignatureMember is the optional detached signature file inside an
// extracted/embedded pack directory (over metadata.json).
const PackSignatureMember = "metadata.json.sig"

// ConfiguredPackPubkey returns the active Ed25519 pack public key, preferring
// the build-time embedPackPubkey over the PACK_PUBKEY environment variable.
func ConfiguredPackPubkey() string {
	if k := strings.TrimSpace(embedPackPubkey); k != "" {
		return k
	}
	return strings.TrimSpace(os.Getenv("PACK_PUBKEY"))
}

// VerifySignature verifies a detached Ed25519 signature over packBytes.
// Both sigText (64 bytes) and pubkeyText (32 bytes) may be encoded as standard
// base64 or hex, matching Naslos-Linux's sign-install-pack.py and
// rust/api/src/upgrade/mod.rs::verify_pack_signature. Fails closed on any
// missing, malformed, or invalid signature or key.
func VerifySignature(packBytes []byte, sigText string, pubkeyText string) error {
	pubTrim := strings.TrimSpace(pubkeyText)
	sigTrim := strings.TrimSpace(sigText)
	if pubTrim == "" && sigTrim != "" {
		return errors.New("pack signature is present but no PACK_PUBKEY is configured; refusing unverified signature")
	}
	if pubTrim == "" {
		return errors.New("pack public key is empty")
	}
	if sigTrim == "" {
		return errors.New("pack signature is missing")
	}
	keyBytes, err := decodeKeyMaterial(pubTrim, ed25519.PublicKeySize, "pack public key")
	if err != nil {
		return err
	}
	sigBytes, err := decodeKeyMaterial(sigTrim, ed25519.SignatureSize, "pack signature")
	if err != nil {
		return err
	}
	if !ed25519.Verify(ed25519.PublicKey(keyBytes), packBytes, sigBytes) {
		return errors.New("pack signature does not verify")
	}
	return nil
}

// VerifyPackSignature enforces the fail-closed signature policy for a pack
// artifact (such as a downloaded .tar.gz tarball):
//   - pubkey configured & signature absent/invalid -> error
//   - signature present & pubkey absent -> error
//   - both present -> VerifySignature
//   - both absent -> nil (unsigned dev pack)
func VerifyPackSignature(packBytes []byte, sigText string, pubkeyText string) error {
	pubTrim := strings.TrimSpace(pubkeyText)
	sigTrim := strings.TrimSpace(sigText)
	switch {
	case pubTrim != "" && sigTrim == "":
		return errors.New("pack public key is configured but pack signature is missing")
	case pubTrim == "" && sigTrim != "":
		return errors.New("pack signature is present but no PACK_PUBKEY is configured; refusing unverified signature")
	case pubTrim == "" && sigTrim == "":
		return nil
	default:
		return VerifySignature(packBytes, sigTrim, pubTrim)
	}
}

// VerifyTarballFile reads packPath and its optional sibling sigPath (defaulting
// to packPath+".sig") and enforces VerifyPackSignature.
func VerifyTarballFile(packPath, sigPath, pubkeyText string) error {
	packBytes, err := os.ReadFile(packPath)
	if err != nil {
		return fmt.Errorf("reading install pack %q: %w", packPath, err)
	}
	if sigPath == "" {
		sigPath = packPath + ".sig"
	}
	sigText := ""
	sigRaw, err := os.ReadFile(sigPath)
	if err == nil {
		sigText = string(sigRaw)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reading install pack signature %q: %w", sigPath, err)
	}
	return VerifyPackSignature(packBytes, sigText, pubkeyText)
}

func decodeKeyMaterial(text string, expected int, what string) ([]byte, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, fmt.Errorf("the %s is empty", what)
	}
	if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(decoded) == expected {
		return decoded, nil
	}
	if len(trimmed)%2 == 0 {
		if decoded, err := hex.DecodeString(trimmed); err == nil && len(decoded) == expected {
			return decoded, nil
		}
	}
	// If base64 decoded cleanly to a wrong length, surface the byte count.
	if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil {
		return nil, fmt.Errorf("the %s must decode to %d bytes (got %d)", what, expected, len(decoded))
	}
	if decoded, err := hex.DecodeString(trimmed); err == nil {
		return nil, fmt.Errorf("the %s must decode to %d bytes (got %d)", what, expected, len(decoded))
	}
	return nil, fmt.Errorf("the %s is not valid base64 or hex", what)
}

// FormatVersion is the metadata schema this loader understands.
const FormatVersion = 1

// PackName is the expected metadata name.
const PackName = "naslos-install-pack"

// ISOSha256Field accepts either a single sha256 string or a per-arch map
// (e.g. {"metal-amd64": "..."}) in metadata.json.
type ISOSha256Field map[string]string

// UnmarshalJSON decodes either a JSON string or a JSON object of arch -> sha256.
func (f *ISOSha256Field) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		if single != "" {
			*f = ISOSha256Field{"metal-amd64": single}
		}
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	*f = ISOSha256Field(m)
	return nil
}

// Metadata mirrors the pack's metadata.json.
type Metadata struct {
	Name              string            `json:"name"`
	FormatVersion     int               `json:"formatVersion"`
	NaslosVersion     string            `json:"naslosVersion"`
	ChartVersion      string            `json:"chartVersion"`
	ChartAppVersion   string            `json:"chartAppVersion"`
	TalosVersion      string            `json:"talosVersion"`
	SchematicID       string            `json:"schematicId"`
	KubernetesVersion string            `json:"kubernetesVersion"`
	ISOUrls           map[string]string `json:"isoUrls"`
	ISOSha256         ISOSha256Field    `json:"isoSha256,omitempty"`
	GeneratedAt       string            `json:"generatedAt"`
	Checksums         map[string]string `json:"checksums"`
}

// ISOURL returns the metal-amd64 ISO URL (the only one published today),
// falling back to the Talos Image Factory URL derived from schematicId and
// talosVersion when isoUrls omits it.
func (m Metadata) ISOURL() string {
	if u := m.ISOUrls["metal-amd64"]; u != "" {
		return u
	}
	if m.SchematicID != "" && m.TalosVersion != "" {
		return fmt.Sprintf("https://factory.talos.dev/image/%s/%s/metal-amd64.iso", m.SchematicID, m.TalosVersion)
	}
	return ""
}

// ISOSha256Hex returns the metal-amd64 ISO sha256 checksum if present in metadata.
func (m Metadata) ISOSha256Hex() string {
	return m.ISOSha256["metal-amd64"]
}

// Pack is a parsed, not-yet-verified install pack.
type Pack struct {
	meta Metadata
	fsys fs.FS
}

// Load parses metadata.json and checks the pack's identity. It does NOT verify
// member checksums — call Verify for that. expectedTalos/expectedSchematic may
// be empty to skip the version gate (tests), otherwise a mismatch is refused.
func Load(fsys fs.FS, expectedTalos, expectedSchematic string) (*Pack, error) {
	raw, err := fs.ReadFile(fsys, "metadata.json")
	if err != nil {
		return nil, fmt.Errorf("install pack has no metadata.json (run `make fetch-pack`): %w", err)
	}
	var meta Metadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, fmt.Errorf("parsing metadata.json: %w", err)
	}
	if meta.Name != PackName {
		return nil, fmt.Errorf("unexpected pack name %q, want %q", meta.Name, PackName)
	}
	if meta.FormatVersion != FormatVersion {
		return nil, fmt.Errorf("unsupported pack formatVersion %d, want %d", meta.FormatVersion, FormatVersion)
	}
	if meta.TalosVersion == "" || meta.SchematicID == "" {
		return nil, errors.New("metadata.json must pin talosVersion and schematicId")
	}
	if expectedTalos != "" && meta.TalosVersion != expectedTalos {
		return nil, fmt.Errorf("pack talosVersion %q != expected %q", meta.TalosVersion, expectedTalos)
	}
	if expectedSchematic != "" && meta.SchematicID != expectedSchematic {
		return nil, fmt.Errorf("pack schematicId %q != expected %q", meta.SchematicID, expectedSchematic)
	}
	return &Pack{meta: meta, fsys: fsys}, nil
}

// ChartVersionLess reports whether deployed < pack, comparing strict X.Y.Z
// versions. A non-semver value is treated as older so a resume converges.
func ChartVersionLess(deployed, pack string) bool {
	d, okD := parseSemver(deployed)
	p, okP := parseSemver(pack)
	if !okP {
		return false
	}
	if !okD {
		return true
	}
	for i := range d {
		if d[i] != p[i] {
			return d[i] < p[i]
		}
	}
	return false
}

func parseSemver(v string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// Metadata returns the pack metadata.
func (p *Pack) Metadata() Metadata { return p.meta }

// Verify recomputes the sha256 of every member listed in metadata.json and
// enforces the detached Ed25519 signature policy when PACK_PUBKEY is set or a
// detached signature file is present alongside the pack.
func (p *Pack) Verify() error {
	return p.VerifyWithPubkey(ConfiguredPackPubkey())
}

// VerifyWithPubkey verifies member checksums and, when a detached
// metadata.json.sig member is present in the pack, verifies it against
// pubkeyText (tarball-level .tar.gz.sig verification is performed by
// VerifyTarballFile at fetch/load time).
func (p *Pack) VerifyWithPubkey(pubkeyText string) error {
	metaRaw, err := fs.ReadFile(p.fsys, "metadata.json")
	if err != nil {
		return fmt.Errorf("reading metadata.json: %w", err)
	}
	if sigRaw, sigErr := fs.ReadFile(p.fsys, PackSignatureMember); sigErr == nil {
		if err := VerifyPackSignature(metaRaw, string(sigRaw), pubkeyText); err != nil {
			return err
		}
	} else if !errors.Is(sigErr, fs.ErrNotExist) {
		return fmt.Errorf("reading %s: %w", PackSignatureMember, sigErr)
	}

	if len(p.meta.Checksums) == 0 {
		return errors.New("metadata.json lists no checksums")
	}
	for rel, want := range p.meta.Checksums {
		rel = path.Clean(rel)
		if strings.HasPrefix(rel, "..") || path.IsAbs(rel) {
			return fmt.Errorf("checksum entry escapes the pack: %q", rel)
		}
		f, err := p.fsys.Open(rel)
		if err != nil {
			return fmt.Errorf("checksum lists a missing member %q: %w", rel, err)
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, f)
		closeErr := f.Close()
		if copyErr != nil {
			return fmt.Errorf("reading %q: %w", rel, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("closing %q: %w", rel, closeErr)
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			return fmt.Errorf("checksum mismatch for %q: got %s, want %s", rel, got, want)
		}
	}

	// The loop above only proves that every *listed* member is intact. A pack
	// may contain an extra file (a chart template, a hook) that Extract then
	// writes and Helm runs; require every member to be covered.
	return fs.WalkDir(p.fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." || toolingMember(name) || d.IsDir() {
			if d != nil && d.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("pack contains a symlink at %q", name)
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("pack contains a symlink at %q", name)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("pack contains a non-regular file at %q", name)
		}
		if _, ok := p.meta.Checksums[name]; !ok {
			return fmt.Errorf(
				"pack member %q is not listed in metadata.checksums; refusing an unverified file",
				name,
			)
		}
		return nil
	})
}

// toolingMember reports files that live beside the pack for the Go package but
// are not pack content: metadata.json cannot hash itself, metadata.json.sig is
// verified by VerifyPackSignature, and README.md and embed.go are this
// package's own files (the embed pattern captures them).
// Everything else must appear in metadata.checksums.
func toolingMember(name string) bool {
	return name == "metadata.json" || name == PackSignatureMember || name == "README.md" || name == "embed.go"
}

// machineConfigPath is the template member.
const machineConfigPath = "machine-config/naslos-installer.yaml.tmpl"

var placeholderRE = regexp.MustCompile(`\{\{[A-Z0-9_]+\}\}`)

// RenderMachineConfig substitutes {{KEY}} placeholders (e.g. NODE_SUBNET,
// INSTALL_DISK) in the pack's machine-config template. It fails if any
// placeholder is left unresolved, so a typo can never reach Talos.
func (p *Pack) RenderMachineConfig(vars map[string]string) ([]byte, error) {
	raw, err := fs.ReadFile(p.fsys, machineConfigPath)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", machineConfigPath, err)
	}
	out := string(raw)
	for k, v := range vars {
		out = strings.ReplaceAll(out, "{{"+k+"}}", v)
	}
	if left := placeholderRE.FindAllString(out, -1); len(left) > 0 {
		return nil, fmt.Errorf("unresolved template placeholders: %s", strings.Join(left, ", "))
	}
	return []byte(out), nil
}

// ReadFile returns the raw bytes of one pack member (relative path). It is
// guarded against escaping the pack so a malformed metadata cannot read the
// host filesystem.
func (p *Pack) ReadFile(rel string) ([]byte, error) {
	rel = path.Clean(rel)
	if strings.HasPrefix(rel, "..") || path.IsAbs(rel) {
		return nil, fmt.Errorf("pack member escapes the pack: %q", rel)
	}
	return fs.ReadFile(p.fsys, rel)
}

// Extract writes the whole pack under dst, preserving its layout.
func (p *Pack) Extract(dst string) error {
	cleanDst := filepath.Clean(dst)
	return fs.WalkDir(p.fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." || toolingMember(name) {
			return nil
		}
		cleanName := path.Clean(name)
		if cleanName == ".." || strings.HasPrefix(cleanName, "../") || path.IsAbs(cleanName) {
			return fmt.Errorf("pack member escapes destination: %q", name)
		}
		target := filepath.Join(cleanDst, filepath.FromSlash(cleanName))
		rel, err := filepath.Rel(cleanDst, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return fmt.Errorf("pack member escapes destination: %q", name)
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := fs.ReadFile(p.fsys, name)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}
