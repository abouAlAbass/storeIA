package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// KeySize is the exact byte length required for AES-256-GCM keys.
	KeySize = 32

	// FormatVersion identifies the current ciphertext envelope format:
	// [1-byte version][12-byte GCM nonce][ciphertext || 16-byte GCM tag].
	FormatVersion byte = 0x01

	// Provider identifiers used as AAD domain separation when encrypting seller API secrets.
	ProviderMetaCAPI      = "meta_capi"
	ProviderTikTokEvents  = "tiktok_events"
	ProviderYalidineID    = "yalidine_api_id"
	ProviderYalidineToken = "yalidine_api_token"
	ProviderGoogleSheets  = "google_sheets"
)

var (
	// ErrInvalidKeyLength is returned when the master key is not 32 bytes.
	ErrInvalidKeyLength = errors.New("aes-256-gcm key must be exactly 32 bytes")

	// ErrUnsupportedVersion is returned when the ciphertext envelope version is unknown.
	ErrUnsupportedVersion = errors.New("unsupported ciphertext format version")

	// ErrCiphertextTooShort is returned when the ciphertext is shorter than version + nonce + tag.
	ErrCiphertextTooShort = errors.New("ciphertext too short")

	// ErrDecryptionFailed is returned when GCM authentication or decryption fails.
	ErrDecryptionFailed = errors.New("ciphertext authentication failed")

	// ErrInvalidTokenContext is returned when tenantID or provider is empty in EncryptToken/DecryptToken.
	ErrInvalidTokenContext = errors.New("tenant id and provider must be non-empty")
)

// Cipher performs authenticated AES-256-GCM encryption and decryption.
// It is safe for concurrent use by multiple goroutines.
type Cipher struct {
	aead cipher.AEAD
	rand io.Reader
}

// NewAESGCM constructs a new AES-256-GCM cipher from a 32-byte key.
func NewAESGCM(key []byte) (*Cipher, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("%w: got %d bytes", ErrInvalidKeyLength, len(key))
	}

	// Copy the key so caller mutations cannot affect the underlying block cipher.
	keyCopy := make([]byte, KeySize)
	copy(keyCopy, key)
	defer clear(keyCopy)

	block, err := aes.NewCipher(keyCopy)
	if err != nil {
		return nil, fmt.Errorf("create aes cipher: %w", err)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create gcm aead: %w", err)
	}

	return &Cipher{
		aead: aead,
		rand: rand.Reader,
	}, nil
}

// Encrypt encrypts plaintext using AES-256-GCM with a fresh cryptographic nonce.
func (c *Cipher) Encrypt(plaintext []byte) ([]byte, error) {
	return c.EncryptWithAAD(plaintext, nil)
}

// Decrypt decrypts and authenticates a ciphertext produced by Encrypt.
func (c *Cipher) Decrypt(ciphertext []byte) ([]byte, error) {
	return c.DecryptWithAAD(ciphertext, nil)
}

// EncryptWithAAD encrypts plaintext and binds additional authenticated data (AAD)
// to the GCM authentication tag without including the AAD in the output.
func (c *Cipher) EncryptWithAAD(plaintext, aad []byte) ([]byte, error) {
	nonceSize := c.aead.NonceSize()
	out := make([]byte, 1+nonceSize, 1+nonceSize+len(plaintext)+c.aead.Overhead())
	out[0] = FormatVersion

	nonce := out[1 : 1+nonceSize]
	if _, err := io.ReadFull(c.rand, nonce); err != nil {
		return nil, fmt.Errorf("generate gcm nonce: %w", err)
	}

	out = c.aead.Seal(out, nonce, plaintext, aad)
	return out, nil
}

// DecryptWithAAD authenticates and decrypts a ciphertext produced by EncryptWithAAD.
func (c *Cipher) DecryptWithAAD(ciphertext, aad []byte) ([]byte, error) {
	nonceSize := c.aead.NonceSize()
	minLen := 1 + nonceSize + c.aead.Overhead()
	if len(ciphertext) < minLen {
		return nil, fmt.Errorf("%w: got %d bytes, need at least %d", ErrCiphertextTooShort, len(ciphertext), minLen)
	}

	if ciphertext[0] != FormatVersion {
		return nil, fmt.Errorf("%w: 0x%02x", ErrUnsupportedVersion, ciphertext[0])
	}

	nonce := ciphertext[1 : 1+nonceSize]
	sealed := ciphertext[1+nonceSize:]

	plaintext, err := c.aead.Open(nil, nonce, sealed, aad)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecryptionFailed, err)
	}

	return plaintext, nil
}

// EncryptString encrypts a UTF-8 string into an AES-256-GCM binary blob.
func (c *Cipher) EncryptString(plaintext string) ([]byte, error) {
	return c.Encrypt([]byte(plaintext))
}

// DecryptString decrypts an AES-256-GCM binary blob back into a UTF-8 string.
func (c *Cipher) DecryptString(ciphertext []byte) (string, error) {
	b, err := c.Decrypt(ciphertext)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// EncryptToken encrypts a seller API secret (Meta, TikTok, Yalidine) while binding
// the tenant ID and provider name as GCM Additional Authenticated Data (AAD),
// preventing ciphertext transplantation across tenants or secret fields.
func (c *Cipher) EncryptToken(tenantID, provider, token string) ([]byte, error) {
	aad, err := tokenAAD(tenantID, provider)
	if err != nil {
		return nil, err
	}
	return c.EncryptWithAAD([]byte(token), aad)
}

// DecryptToken decrypts a seller API secret encrypted with EncryptToken,
// verifying that it belongs to the exact same tenant ID and provider.
func (c *Cipher) DecryptToken(tenantID, provider string, ciphertext []byte) (string, error) {
	aad, err := tokenAAD(tenantID, provider)
	if err != nil {
		return "", err
	}
	plain, err := c.DecryptWithAAD(ciphertext, aad)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func tokenAAD(tenantID, provider string) ([]byte, error) {
	tid := strings.TrimSpace(strings.ToLower(tenantID))
	prov := strings.TrimSpace(strings.ToLower(provider))
	if tid == "" || prov == "" {
		return nil, ErrInvalidTokenContext
	}
	return []byte("tenant:" + tid + "|provider:" + prov), nil
}
