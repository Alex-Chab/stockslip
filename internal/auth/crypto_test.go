package auth

import (
	"crypto/sha256"
	"strings"
	"testing"
)

func TestEncryptDecryptSecret(t *testing.T) {
	key := sha256.Sum256([]byte("test-encryption-key"))
	plain := "JBSWY3DPEHPK3PXP"

	enc, err := EncryptSecret(key[:], plain)
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}
	if enc == plain || enc == "" {
		t.Fatalf("expected encrypted ciphertext, got %q", enc)
	}

	got, err := DecryptSecret(key[:], enc)
	if err != nil {
		t.Fatalf("DecryptSecret: %v", err)
	}
	if got != plain {
		t.Fatalf("DecryptSecret = %q, want %q", got, plain)
	}

	wrongKey := sha256.Sum256([]byte("wrong-key"))
	if _, err := DecryptSecret(wrongKey[:], enc); err == nil {
		t.Fatalf("expected error decrypting with wrong key")
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes, err := GenerateRecoveryCodes(8)
	if err != nil {
		t.Fatalf("GenerateRecoveryCodes: %v", err)
	}
	if len(codes) != 8 {
		t.Fatalf("got %d codes, want 8", len(codes))
	}
	for _, c := range codes {
		if len(c) != 9 || c[4] != '-' {
			t.Fatalf("unexpected recovery code format: %q", c)
		}
		h1 := HashRecoveryCode(c)
		h2 := HashRecoveryCode(strings.ToLower(strings.ReplaceAll(c, "-", " ")))
		if h1 != h2 {
			t.Fatalf("HashRecoveryCode normalization mismatch for %q", c)
		}
	}
}

func TestGeneratePKCE(t *testing.T) {
	v, c, err := GeneratePKCE()
	if err != nil {
		t.Fatalf("GeneratePKCE: %v", err)
	}
	if len(v) < 32 || len(c) < 32 || v == c {
		t.Fatalf("unexpected PKCE values: verifier=%q challenge=%q", v, c)
	}
}

func TestCheckPasswordRejectsEmptyHash(t *testing.T) {
	if CheckPassword("", "anything") {
		t.Fatalf("expected empty hash to fail password check")
	}
	if CheckPassword("$2a$10$invalid", "") {
		t.Fatalf("expected empty plain password to fail password check")
	}
}
