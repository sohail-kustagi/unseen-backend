package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
)

// EncryptAESGCM encrypts plaintext with AES-256-GCM and prepends a random 12-byte nonce.
func EncryptAESGCM(key []byte, plaintext string) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("AES-256-GCM requires 32-byte key, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, []byte(plaintext), nil), nil
}

// DecryptAESGCM splits the leading 12-byte nonce and authenticates/decrypts the ciphertext.
func DecryptAESGCM(key []byte, blob []byte) (string, error) {
	if len(key) != 32 {
		return "", fmt.Errorf("AES-256-GCM requires 32-byte key, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(blob) < ns {
		return "", errors.New("ciphertext shorter than nonce")
	}
	nonce, ciphertext := blob[:ns], blob[ns:]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt failed: %w", err)
	}
	return string(plain), nil
}

// EmailHMAC computes a deterministic HMAC-SHA256 lookup hash for a normalized email.
func EmailHMAC(secret, email string) []byte {
	normalized := strings.ToLower(strings.TrimSpace(email))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(normalized))
	return mac.Sum(nil)
}

// DerivePublicHandle produces the exact opaque handle matching Python's _derive_public_handle:
// HMAC-SHA256(secret, userID) -> "CAND-" + uppercase first 6 hex chars.
func DerivePublicHandle(secret, userID string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(userID))
	hexDigest := hex.EncodeToString(mac.Sum(nil))
	return "CAND-" + strings.ToUpper(hexDigest[:6])
}
