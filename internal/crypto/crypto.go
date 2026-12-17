// Package crypto implements Actual Budget's end-to-end encryption primitives:
// PBKDF2-HMAC-SHA512 key derivation and AES-256-GCM authenticated encryption.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
)

const (
	pbkdf2Iterations = 10_000
	keyLength        = 32 // AES-256
	ivLength         = 12 // Standard GCM nonce size
	// AlgorithmAESGCM is the cipher identifier stored in Actual's encryptMeta.
	AlgorithmAESGCM = "aes-256-gcm"
)

// ErrDecryptionFailed is returned when AES-GCM decryption or authentication fails.
var ErrDecryptionFailed = errors.New("decryption failed: invalid key or corrupted ciphertext")

// EncryptMeta matches Actual Budget's encryption metadata JSON object.
type EncryptMeta struct {
	KeyID     string `json:"keyId"`
	Algorithm string `json:"algorithm"`
	IV        string `json:"iv"`
	AuthTag   string `json:"authTag"`
}

// EncryptedPayload holds base64-encoded ciphertext and its AES-GCM metadata.
type EncryptedPayload struct {
	Value string      `json:"value"`
	Meta  EncryptMeta `json:"meta"`
}

// DeriveKey derives a 32-byte AES-256 master key from a user encryption password
// and salt using PBKDF2-HMAC-SHA512 (10,000 iterations), matching Actual Budget.
func DeriveKey(password, salt string) ([]byte, error) {
	if password == "" {
		return nil, errors.New("encryption password must not be empty")
	}
	if salt == "" {
		return nil, errors.New("encryption salt must not be empty")
	}
	return pbkdf2.Key(sha512.New, password, []byte(salt), pbkdf2Iterations, keyLength)
}

// EncryptRaw encrypts plaintext using AES-256-GCM with a random 12-byte IV and
// returns the raw iv, authTag, and ciphertext separately.
func EncryptRaw(masterKey, plaintext []byte) (iv, authTag, ciphertext []byte, err error) {
	block, err := aes.NewCipher(masterKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create GCM mode: %w", err)
	}

	iv = make([]byte, ivLength)
	if _, err := rand.Read(iv); err != nil {
		return nil, nil, nil, fmt.Errorf("generate IV: %w", err)
	}

	sealed := gcm.Seal(nil, iv, plaintext, nil)
	tagSize := gcm.Overhead()
	ciphertext = sealed[:len(sealed)-tagSize]
	authTag = sealed[len(sealed)-tagSize:]
	return iv, authTag, ciphertext, nil
}

// Encrypt encrypts plaintext and returns a base64-encoded EncryptedPayload
// suitable for Actual's HTTP upload and key verification APIs.
func Encrypt(keyID string, masterKey, plaintext []byte) (*EncryptedPayload, error) {
	iv, authTag, ciphertext, err := EncryptRaw(masterKey, plaintext)
	if err != nil {
		return nil, err
	}
	return &EncryptedPayload{
		Value: base64.StdEncoding.EncodeToString(ciphertext),
		Meta: EncryptMeta{
			KeyID:     keyID,
			Algorithm: AlgorithmAESGCM,
			IV:        base64.StdEncoding.EncodeToString(iv),
			AuthTag:   base64.StdEncoding.EncodeToString(authTag),
		},
	}, nil
}

// Decrypt decrypts AES-256-GCM ciphertext given separate iv and authTag bytes.
func Decrypt(masterKey, iv, ciphertext, authTag []byte) ([]byte, error) {
	block, err := aes.NewCipher(masterKey)
	if err != nil {
		return nil, fmt.Errorf("create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create GCM mode: %w", err)
	}
	if len(iv) != gcm.NonceSize() {
		return nil, fmt.Errorf("%w: invalid IV length %d", ErrDecryptionFailed, len(iv))
	}

	combined := make([]byte, len(ciphertext)+len(authTag))
	copy(combined, ciphertext)
	copy(combined[len(ciphertext):], authTag)

	plaintext, err := gcm.Open(nil, iv, combined, nil)
	if err != nil {
		return nil, ErrDecryptionFailed
	}
	return plaintext, nil
}

// DecryptWithMeta decrypts raw ciphertext bytes using base64-encoded IV and AuthTag from EncryptMeta.
func DecryptWithMeta(masterKey, ciphertext []byte, meta EncryptMeta) ([]byte, error) {
	if meta.IV == "" || meta.AuthTag == "" {
		return nil, fmt.Errorf("%w: missing iv or authTag in metadata", ErrDecryptionFailed)
	}
	iv, err := base64.StdEncoding.DecodeString(meta.IV)
	if err != nil {
		return nil, fmt.Errorf("decode iv: %w", err)
	}
	authTag, err := base64.StdEncoding.DecodeString(meta.AuthTag)
	if err != nil {
		return nil, fmt.Errorf("decode authTag: %w", err)
	}
	return Decrypt(masterKey, iv, ciphertext, authTag)
}
