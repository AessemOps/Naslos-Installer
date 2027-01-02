package installpack

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifySignatureRoundTripAndFailClosed(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("naslos-install-pack-bytes-v1")
	sig := ed25519.Sign(priv, payload)

	pubB64 := base64.StdEncoding.EncodeToString(pub)
	sigB64 := base64.StdEncoding.EncodeToString(sig)
	pubHex := hex.EncodeToString(pub)
	sigHex := hex.EncodeToString(sig)

	if err := VerifySignature(payload, sigB64, pubB64); err != nil {
		t.Fatalf("base64 VerifySignature failed: %v", err)
	}
	if err := VerifySignature(payload, sigHex, pubHex); err != nil {
		t.Fatalf("hex VerifySignature failed: %v", err)
	}
	if err := VerifySignature(append(payload, '!'), sigB64, pubB64); err == nil {
		t.Fatal("tampered payload must fail verification")
	}

	otherPub, _, _ := ed25519.GenerateKey(rand.Reader)
	if err := VerifySignature(payload, sigB64, base64.StdEncoding.EncodeToString(otherPub)); err == nil {
		t.Fatal("wrong public key must fail verification")
	}
	if err := VerifyPackSignature(payload, "", pubB64); err == nil {
		t.Fatal("configured pubkey with missing signature must fail closed")
	}
	if err := VerifyPackSignature(payload, sigB64, ""); err == nil {
		t.Fatal("present signature without configured pubkey must fail closed")
	}
	if err := VerifyPackSignature(payload, "", ""); err != nil {
		t.Fatalf("unsigned dev pack with no pubkey should pass, got: %v", err)
	}

	dir := t.TempDir()
	packPath := filepath.Join(dir, "pack.tar.gz")
	if err := os.WriteFile(packPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(packPath+".sig", []byte(sigB64+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyTarballFile(packPath, "", pubB64); err != nil {
		t.Fatalf("VerifyTarballFile valid: %v", err)
	}
	if err := VerifyTarballFile(packPath, "", ""); err == nil {
		t.Fatal("VerifyTarballFile with present .sig and empty pubkey must fail")
	}
}
