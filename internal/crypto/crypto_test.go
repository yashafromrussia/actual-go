package crypto

import (
	"bytes"
	"encoding/base64"
	"errors"
	"testing"
)

func TestDeriveKeyDeterministic(t *testing.T) {
	k1, err := DeriveKey("my-secret-password", "some-base64-salt==")
	if err != nil {
		t.Fatalf("DeriveKey failed: %v", err)
	}
	if len(k1) != 32 {
		t.Fatalf("expected 32-byte key, got %d", len(k1))
	}

	k2, err := DeriveKey("my-secret-password", "some-base64-salt==")
	if err != nil {
		t.Fatalf("DeriveKey failed: %v", err)
	}
	if !bytes.Equal(k1, k2) {
		t.Fatal("expected identical keys for identical password and salt")
	}

	k3, err := DeriveKey("different-password", "some-base64-salt==")
	if err != nil {
		t.Fatalf("DeriveKey failed: %v", err)
	}
	if bytes.Equal(k1, k3) {
		t.Fatal("expected different keys for different passwords")
	}
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key, err := DeriveKey("budget-passphrase", "c2FsdDEyMzQ1Njc4OTA=")
	if err != nil {
		t.Fatalf("DeriveKey failed: %v", err)
	}

	plaintext := []byte("hello actual budget crdt payload")
	payload, err := Encrypt("key-123", key, plaintext)
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}

	if payload.Meta.KeyID != "key-123" {
		t.Errorf("expected keyId key-123, got %q", payload.Meta.KeyID)
	}
	if payload.Meta.Algorithm != AlgorithmAESGCM {
		t.Errorf("expected algorithm %q, got %q", AlgorithmAESGCM, payload.Meta.Algorithm)
	}

	ct, err := base64.StdEncoding.DecodeString(payload.Value)
	if err != nil {
		t.Fatalf("decode ciphertext: %v", err)
	}

	got, err := DecryptWithMeta(key, ct, payload.Meta)
	if err != nil {
		t.Fatalf("DecryptWithMeta failed: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("round-trip mismatch: got %q, want %q", got, plaintext)
	}

	// Wrong key must fail with ErrDecryptionFailed
	wrongKey, _ := DeriveKey("wrong-passphrase", "c2FsdDEyMzQ1Njc4OTA=")
	_, err = DecryptWithMeta(wrongKey, ct, payload.Meta)
	if !errors.Is(err, ErrDecryptionFailed) {
		t.Fatalf("expected ErrDecryptionFailed, got %v", err)
	}
}
