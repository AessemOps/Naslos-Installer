// Package archive builds the recovery ZIP the installer leaves behind.
//
// It contains the Talos credentials (talosconfig, controlplane, secrets bundle),
// the kubeconfig, the schematic, the ISO link and a README with the recovery
// steps, admin username, TOTP issuer and login URL. It NEVER contains the admin
// password, and the README warns that the node's buddy-identity.json is the
// backup KEK (docs/installer-contract.md).
package archive

import (
	"archive/zip"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	encMagic      = "NASLOSREC1"
	encSaltBytes  = 16
	encNonceBytes = 12
	encIterations = 600_000
)

// Options describe the recovery archive.
type Options struct {
	Dir           string // output directory
	StateDir      string // where the engine persisted the credentials
	Domain        string
	AdminUser     string
	LoginURL      string
	NaslosVersion string
	TalosVersion  string
	SchematicID   string
	ISOURL        string
	Passphrase    string                            // optional: when non-empty, writes an AES-256-GCM encrypted .zip.enc bundle
	ReadMember    func(name string) ([]byte, error) // pack reader, for schematic/naslos.yaml
	Now           time.Time
}

// stateMembers are copied verbatim from the state directory into the ZIP.
var stateMembers = []string{
	"talosconfig",
	"controlplane.yaml",
	"talos-secrets.json",
	"kubeconfig",
}

// Build writes the recovery ZIP (or an AES-256-GCM encrypted `.zip.enc` when
// Options.Passphrase is set) and returns its path.
func Build(o Options) (string, error) {
	if o.Now.IsZero() {
		o.Now = time.Now().UTC()
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return "", fmt.Errorf("creating the output directory: %w", err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write := func(name string, data []byte) error {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: o.Now})
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}

	for _, member := range stateMembers {
		data, err := os.ReadFile(filepath.Join(o.StateDir, member))
		if err != nil {
			return "", fmt.Errorf("reading state member %s: %w", member, err)
		}
		if err := write(member, data); err != nil {
			return "", err
		}
	}

	if o.ReadMember != nil {
		if data, err := o.ReadMember("schematic/naslos.yaml"); err == nil {
			if err := write("schematic/naslos.yaml", data); err != nil {
				return "", err
			}
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("reading the schematic: %w", err)
		}
	}

	if err := write("ISO.md", []byte(isoDoc(o))); err != nil {
		return "", err
	}
	if err := write("README.txt", []byte(readme(o))); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", fmt.Errorf("finalising recovery ZIP: %w", err)
	}

	payload := buf.Bytes()
	ext := ".zip"
	if o.Passphrase != "" {
		enc, err := EncryptBytes(payload, o.Passphrase)
		if err != nil {
			return "", fmt.Errorf("encrypting recovery archive: %w", err)
		}
		payload = enc
		ext = ".zip.enc"
	}

	name := fmt.Sprintf("naslos-recovery-%s-%s%s", o.Domain, o.Now.Format("20060102T150405Z"), ext)
	path := filepath.Join(o.Dir, name)

	// Write to a temp file and rename so a partial write never leaves a
	// truncated recovery bundle at the final path.
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("creating %s: %w", path, err)
	}
	complete := false
	defer func() {
		_ = f.Close()
		if !complete {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(payload); err != nil {
		return "", fmt.Errorf("writing %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		return "", fmt.Errorf("flushing %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("closing %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", fmt.Errorf("publishing %s: %w", path, err)
	}
	complete = true
	return path, nil
}

// EncryptBytes wraps plaintext in the authenticated NASLOSREC1 envelope
// (PBKDF2-HMAC-SHA256 600k iterations -> AES-256-GCM).
func EncryptBytes(plaintext []byte, passphrase string) ([]byte, error) {
	if passphrase == "" {
		return nil, errors.New("passphrase is required")
	}
	salt := make([]byte, encSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("generating salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, encIterations, 32)
	if err != nil {
		return nil, fmt.Errorf("deriving key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, encNonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generating nonce: %w", err)
	}
	ciphertext := gcm.Seal(nil, nonce, plaintext, []byte(encMagic))
	out := make([]byte, 0, len(encMagic)+len(salt)+len(nonce)+len(ciphertext))
	out = append(out, encMagic...)
	out = append(out, salt...)
	out = append(out, nonce...)
	out = append(out, ciphertext...)
	return out, nil
}

// DecryptBytes opens a NASLOSREC1 envelope encrypted by EncryptBytes.
func DecryptBytes(raw []byte, passphrase string) ([]byte, error) {
	headerLen := len(encMagic) + encSaltBytes + encNonceBytes
	if len(raw) <= headerLen || string(raw[:len(encMagic)]) != encMagic {
		return nil, errors.New("not a valid encrypted Naslos recovery archive")
	}
	salt := raw[len(encMagic) : len(encMagic)+encSaltBytes]
	nonce := raw[len(encMagic)+encSaltBytes : headerLen]
	ciphertext := raw[headerLen:]
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, encIterations, 32)
	if err != nil {
		return nil, fmt.Errorf("deriving key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, []byte(encMagic))
	if err != nil {
		return nil, errors.New("decryption failed (wrong passphrase or corrupted archive)")
	}
	return plain, nil
}

// DecryptFile decrypts encPath to a new file at outPath (mode 0600), refusing
// to overwrite an existing file so old permissions or data are never clobbered.
func DecryptFile(encPath, outPath, passphrase string) error {
	raw, err := os.ReadFile(encPath)
	if err != nil {
		return err
	}
	plain, err := DecryptBytes(raw, passphrase)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(plain)
	closeErr := f.Close()
	if writeErr != nil {
		_ = os.Remove(outPath)
		return writeErr
	}
	return closeErr
}

func isoDoc(o Options) string {
	var b strings.Builder
	fmt.Fprintln(&b, "# Recovery ISO")
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, "- Naslos version: %s\n", o.NaslosVersion)
	fmt.Fprintf(&b, "- Talos version:  %s\n", o.TalosVersion)
	fmt.Fprintf(&b, "- Schematic:      %s\n", o.SchematicID)
	fmt.Fprintf(&b, "- ISO URL:        %s\n", o.ISOURL)
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "Boot a replacement machine from this ISO (factory.talos.dev builds it")
	fmt.Fprintln(&b, "from the schematic above) and re-run the installer, or use the Talos")
	fmt.Fprintln(&b, "credentials in this archive with talosctl.")
	return b.String()
}

func readme(o Options) string {
	var b strings.Builder
	fmt.Fprintln(&b, "Naslos recovery bundle")
	fmt.Fprintln(&b, "======================")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "MASTER CREDENTIAL - store offline, never share.")
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, "Login URL:   %s\n", o.LoginURL)
	fmt.Fprintf(&b, "Admin user:  %s\n", o.AdminUser)
	fmt.Fprintf(&b, "TOTP issuer: %s\n", o.Domain)
	fmt.Fprintf(&b, "Naslos:      %s\n", o.NaslosVersion)
	fmt.Fprintf(&b, "Talos:       %s\n", o.TalosVersion)
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "Contents:")
	fmt.Fprintln(&b, "  talosconfig, controlplane.yaml, talos-secrets.json - Talos credentials")
	fmt.Fprintln(&b, "  kubeconfig                                        - cluster admin access")
	fmt.Fprintln(&b, "  schematic/naslos.yaml                             - exact image definition")
	fmt.Fprintln(&b, "  ISO.md                                            - replacement ISO link")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "The administrator password is deliberately NOT included.")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "IMPORTANT: on the node, /var/lib/naslos/buddy-identity.json is the")
	fmt.Fprintln(&b, "Buddy Backup key-encryption-key. If it is lost, every stored backup")
	fmt.Fprintln(&b, "becomes unreadable. Back it up separately and keep it with this ZIP.")
	fmt.Fprintln(&b, "(The naslos namespace is helm.sh/resource-policy: keep, so a release")
	fmt.Fprintln(&b, "uninstall does not delete it; deleting the namespace does.)")
	return b.String()
}
