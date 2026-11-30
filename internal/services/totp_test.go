package services

import (
	"bytes"
	"testing"
)

func TestTOTPReferenceVectors(t *testing.T) {
	// RFC 6238 Appendix B, SHA-1, truncated to the six digits used by this app.
	secret := []byte("12345678901234567890")
	for _, tc := range []struct {
		unix int64
		want string
	}{{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"}, {1234567890, "005924"}, {2000000000, "279037"}, {20000000000, "353130"}} {
		if got := totpCode(secret, tc.unix/30); got != tc.want {
			t.Errorf("TOTP at %d = %s, want %s", tc.unix, got, tc.want)
		}
	}
}

func TestTOTPSecretEncryption(t *testing.T) {
	key := []byte("persistent instance secret")
	secret := []byte("a random account secret")
	a := totpCipher(key)
	ciphertext := a.Seal(nil, nil, secret, accountBinding(42))
	second := a.Seal(nil, nil, secret, accountBinding(42))
	if bytes.Contains(ciphertext, secret) || bytes.Equal(ciphertext, second) {
		t.Fatal("unencrypted or deterministic seed storage")
	}
	plain, err := totpCipher(key).Open(nil, nil, ciphertext, accountBinding(42))
	if err != nil || !bytes.Equal(plain, secret) {
		t.Fatal("cannot recover seed after restart")
	}
	if _, err := a.Open(nil, nil, ciphertext, accountBinding(41)); err == nil {
		t.Fatal("accepted seed copied to another account")
	}
	if _, err := totpCipher([]byte("different instance")).Open(nil, nil, ciphertext, accountBinding(42)); err == nil {
		t.Fatal("accepted seed copied to another instance")
	}
	ciphertext[len(ciphertext)-1] ^= 1
	if _, err := a.Open(nil, nil, ciphertext, accountBinding(42)); err == nil {
		t.Fatal("accepted modified ciphertext")
	}
}
