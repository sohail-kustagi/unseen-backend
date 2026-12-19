package vault

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestEncryptDecryptAESGCM(t *testing.T) {
	key, err := hex.DecodeString("7f4a9c2e8b1d6f3a0c5e9d2b4f7a1c8e3d6b9a2f5c8e1b4d7a0f3c6e9b2d5a8c")
	if err != nil {
		t.Fatalf("decode key: %v", err)
	}
	orig := "Suresh Kumar"
	blob, err := EncryptAESGCM(key, orig)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if bytes.Contains(blob, []byte(orig)) {
		t.Fatal("ciphertext must not contain plaintext")
	}
	got, err := DecryptAESGCM(key, blob)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if got != orig {
		t.Fatalf("got %q, want %q", got, orig)
	}

	// Tamper rejection
	tampered := append([]byte(nil), blob...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := DecryptAESGCM(key, tampered); err == nil {
		t.Fatal("expected tamper error on modified ciphertext")
	}
}

func TestEmailHMACNormalized(t *testing.T) {
	h1 := EmailHMAC("sec", "  Rahul.Sharma@IITB.ac.in ")
	h2 := EmailHMAC("sec", "rahul.sharma@iitb.ac.in")
	if !bytes.Equal(h1, h2) {
		t.Fatal("expected normalized email HMACs to match")
	}
}

func TestDerivePublicHandleParityWithPython(t *testing.T) {
	secret := "unseen-talent-blind-handle-secret-v1"
	uid := "00000000-0000-4000-8000-000000000001"
	got := DerivePublicHandle(secret, uid)

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(uid))
	want := "CAND-" + strings.ToUpper(hex.EncodeToString(mac.Sum(nil))[:6])
	if got != want {
		t.Fatalf("handle mismatch: got %q want %q", got, want)
	}
}
