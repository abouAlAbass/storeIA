package crypto

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func testKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("failed to generate random key: %v", err)
	}
	return key
}

func TestNewAESGCM_KeyValidation(t *testing.T) {
	invalidLengths := []int{0, 16, 24, 31, 33, 64}
	for _, n := range invalidLengths {
		if _, err := NewAESGCM(make([]byte, n)); !errors.Is(err, ErrInvalidKeyLength) {
			t.Errorf("len=%d: expected ErrInvalidKeyLength, got %v", n, err)
		}
	}

	if _, err := NewAESGCM(testKey(t)); err != nil {
		t.Fatalf("expected valid 32-byte key to succeed, got: %v", err)
	}
}

func TestEncryptDecrypt_RoundTripAndNonceUniqueness(t *testing.T) {
	c, err := NewAESGCM(testKey(t))
	if err != nil {
		t.Fatalf("NewAESGCM failed: %v", err)
	}

	samples := []string{
		"",
		"EAABsbCS1iHgBA...meta_capi_token",
		"tt_access_token_9f8e7d6c5b4a",
		"yalidine_token_dz_الجزائر_58",
	}

	for _, sample := range samples {
		blob1, err := c.EncryptString(sample)
		if err != nil {
			t.Fatalf("EncryptString(%q) failed: %v", sample, err)
		}
		blob2, err := c.EncryptString(sample)
		if err != nil {
			t.Fatalf("second EncryptString(%q) failed: %v", sample, err)
		}

		if bytes.Equal(blob1, blob2) {
			t.Fatalf("expected unique nonces to produce distinct ciphertexts for %q", sample)
		}

		got, err := c.DecryptString(blob1)
		if err != nil {
			t.Fatalf("DecryptString failed: %v", err)
		}
		if got != sample {
			t.Fatalf("round-trip mismatch: got %q, want %q", got, sample)
		}
	}
}

func TestEncryptToken_AADPreventsCrossTenantAndCrossProviderReuse(t *testing.T) {
	c, err := NewAESGCM(testKey(t))
	if err != nil {
		t.Fatalf("NewAESGCM failed: %v", err)
	}

	tenantA := "11111111-1111-4111-8111-111111111111"
	tenantB := "22222222-2222-4222-8222-222222222222"
	secret := "EAAG_meta_secret_token"

	enc, err := c.EncryptToken(tenantA, ProviderMetaCAPI, secret)
	if err != nil {
		t.Fatalf("EncryptToken failed: %v", err)
	}

	got, err := c.DecryptToken(tenantA, ProviderMetaCAPI, enc)
	if err != nil {
		t.Fatalf("DecryptToken failed: %v", err)
	}
	if got != secret {
		t.Fatalf("got %q, want %q", got, secret)
	}

	// Cross-tenant decryption must fail.
	if _, err := c.DecryptToken(tenantB, ProviderMetaCAPI, enc); !errors.Is(err, ErrDecryptionFailed) {
		t.Fatalf("expected ErrDecryptionFailed for wrong tenant, got %v", err)
	}

	// Cross-provider decryption must fail.
	if _, err := c.DecryptToken(tenantA, ProviderTikTokEvents, enc); !errors.Is(err, ErrDecryptionFailed) {
		t.Fatalf("expected ErrDecryptionFailed for wrong provider, got %v", err)
	}

	// Empty context rejected.
	if _, err := c.EncryptToken("", ProviderYalidineToken, secret); !errors.Is(err, ErrInvalidTokenContext) {
		t.Fatalf("expected ErrInvalidTokenContext, got %v", err)
	}
}

func TestDecrypt_TamperingAndErrors(t *testing.T) {
	c1, _ := NewAESGCM(testKey(t))
	c2, _ := NewAESGCM(testKey(t))

	enc, err := c1.EncryptString("yalidine-secret-123")
	if err != nil {
		t.Fatalf("EncryptString failed: %v", err)
	}

	// Wrong key.
	if _, err := c2.Decrypt(enc); !errors.Is(err, ErrDecryptionFailed) {
		t.Fatalf("expected ErrDecryptionFailed with wrong key, got %v", err)
	}

	// Tampered ciphertext byte.
	tampered := append([]byte(nil), enc...)
	tampered[len(tampered)-1] ^= 0x01
	if _, err := c1.Decrypt(tampered); !errors.Is(err, ErrDecryptionFailed) {
		t.Fatalf("expected ErrDecryptionFailed for tampered tag, got %v", err)
	}

	// Unsupported version.
	badVer := append([]byte(nil), enc...)
	badVer[0] = 0x99
	if _, err := c1.Decrypt(badVer); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("expected ErrUnsupportedVersion, got %v", err)
	}

	// Truncated ciphertext.
	if _, err := c1.Decrypt(enc[:10]); !errors.Is(err, ErrCiphertextTooShort) {
		t.Fatalf("expected ErrCiphertextTooShort, got %v", err)
	}
}
