package services

import (
	"bytes"
	"crypto/sha256"
	"encoding/base32"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/go-chi/jwtauth/v5"
)

func TestTwoFactorStoredCredentials(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	users := repos.NewUserRepo(db)
	start := func(key []byte) AuthService {
		return NewAuthService(users, repos.NewScheduleRepo(db), NewCryptoService(key), jwtauth.New("HS256", key, nil), repos.NewTwoFactorRepo(db), key)
	}
	key := []byte("test-only persistent instance secret")
	auth := start(key)
	const password = "a fixture password"
	login, err := auth.Register("test@example.test", password, "")
	if err != nil {
		t.Fatal(err)
	}
	u := login.User
	setup, err := auth.StartTwoFactor(u, password)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(setup.Secret)
	if err != nil {
		t.Fatal(err)
	}
	var sealed []byte
	if err := db.QueryRow(`SELECT sealed_secret FROM user_two_factor WHERE user_id=?`, u.ID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, seed) || bytes.Contains(sealed, []byte(setup.Secret)) {
		t.Fatal("seed stored in plaintext")
	}
	decrypted, err := totpCipher(key).Open(nil, nil, sealed, accountBinding(u.ID))
	if err != nil || !bytes.Equal(decrypted, seed) {
		t.Fatal("wrong seed stored")
	}
	// A new service with the same instance key can finish the pending setup.
	codes, err := start(key).ConfirmTwoFactor(u, totpCode(seed, time.Now().Unix()/30))
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM two_factor_recovery WHERE user_id=?`, u.ID).Scan(&count); err != nil || count != len(codes) || count != 8 {
		t.Fatalf("stored %d recovery digests, error %v", count, err)
	}
	for _, code := range codes {
		sum := sha256.Sum256([]byte(code))
		if err := db.QueryRow(`SELECT count(*) FROM two_factor_recovery WHERE user_id=? AND digest=?`, u.ID, sum[:]).Scan(&count); err != nil || count != 1 {
			t.Fatal("missing recovery-code digest")
		}
	}
	// Losing the encryption key cannot silently turn the second factor off.
	other := start([]byte("different instance secret"))
	if _, err := other.Login(u.Email, password, totpCode(seed, time.Now().Unix()/30)); err == nil {
		t.Fatal("accepted TOTP under wrong instance key")
	}
	if _, err := other.Login(u.Email, password, codes[0]); err != nil {
		t.Fatalf("recovery after losing instance key: %v", err)
	}
}
