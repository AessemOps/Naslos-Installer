// Package doctor inspects a Naslos recovery archive (.zip or .zip.enc) for
// Day-2 diagnostics without modifying the node.
package doctor

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/AessemOps/Naslos-Installer/internal/archive"
)

// Report summarizes the integrity and contents of a recovery archive.
type Report struct {
	Path       string   `json:"path"`
	Encrypted  bool     `json:"encrypted"`
	Valid      bool     `json:"valid"`
	Files      []string `json:"files"`
	HasTalos   bool     `json:"hasTalosconfig"`
	HasKube    bool     `json:"hasKubeconfig"`
	HasIsoInfo bool     `json:"hasIsoInfo"`
	Errors     []string `json:"errors,omitempty"`
}

// Inspect reads and validates a plaintext .zip or NASLOSREC1-encrypted
// .zip.enc recovery archive.
func Inspect(path, passphrase string) (*Report, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading recovery archive: %w", err)
	}
	rep := &Report{Path: path}
	zipBytes := raw
	if strings.HasPrefix(string(raw), "NASLOSREC1") {
		rep.Encrypted = true
		if passphrase == "" {
			return nil, errors.New("recovery archive is encrypted; set NASLOS_RECOVERY_PASSPHRASE")
		}
		plain, err := archive.DecryptBytes(raw, passphrase)
		if err != nil {
			return nil, err
		}
		zipBytes = plain
	}

	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		rep.Errors = append(rep.Errors, fmt.Sprintf("invalid ZIP archive: %v", err))
		return rep, nil
	}
	const maxMemberBytes = 4 << 20
	readMember := func(f *zip.File) ([]byte, error) {
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		data, err := io.ReadAll(io.LimitReader(rc, maxMemberBytes+1))
		if err != nil {
			return nil, err
		}
		if len(data) > maxMemberBytes {
			return nil, fmt.Errorf("file exceeds %d byte limit", maxMemberBytes)
		}
		if len(bytes.TrimSpace(data)) == 0 {
			return nil, errors.New("file is empty")
		}
		return data, nil
	}
	for _, f := range zr.File {
		rep.Files = append(rep.Files, f.Name)
		switch f.Name {
		case "talosconfig":
			if _, err := readMember(f); err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("unreadable talosconfig: %v", err))
			} else {
				rep.HasTalos = true
			}
		case "kubeconfig":
			if _, err := readMember(f); err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("unreadable kubeconfig: %v", err))
			} else {
				rep.HasKube = true
			}
		case "ISO.md", "recovery-iso.md":
			if _, err := readMember(f); err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("unreadable %s: %v", f.Name, err))
			} else {
				rep.HasIsoInfo = true
			}
		}
	}
	sort.Strings(rep.Files)
	if !rep.HasTalos {
		rep.Errors = append(rep.Errors, "missing or invalid talosconfig")
	}
	if !rep.HasKube {
		rep.Errors = append(rep.Errors, "missing or invalid kubeconfig")
	}
	if !rep.HasIsoInfo {
		rep.Errors = append(rep.Errors, "missing or invalid ISO.md")
	}
	rep.Valid = len(rep.Errors) == 0
	return rep, nil
}
