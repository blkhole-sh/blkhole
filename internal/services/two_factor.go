package services

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"net/url"
	"strings"
	"time"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
)

// FactorSetup is returned only to the user who just reauthenticated.
type FactorSetup struct {
	Secret     string `json:"secret"`
	OTPAuthURL string `json:"otpauthUrl"`
}

func (as *authService) passwordMatches(u *model.User, password string) bool {
	valid, err := as.cryptoService.VerifyPassword(password, u.PasswordHash)
	return err == nil && valid
}

func (as *authService) StartTwoFactor(u *model.User, password string) (*FactorSetup, error) {
	if !as.passwordMatches(u, password) {
		return nil, ErrInvalidCredentials
	}
	seed := make([]byte, 20) // SHA-1 HMAC key size recommended by RFC 6238.
	rand.Read(seed)
	sealed := as.factorCipher.Seal(nil, nil, seed, accountBinding(u.ID))
	if err := as.factors.BeginSetup(u, sealed, time.Now()); err != nil {
		return nil, err
	}
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(seed)
	const issuer = "blkhole"
	params := url.Values{"secret": {secret}, "issuer": {issuer}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"}}
	return &FactorSetup{Secret: secret, OTPAuthURL: "otpauth://totp/" + url.PathEscape(issuer+":"+u.Email) + "?" + params.Encode()}, nil
}

func (as *authService) ConfirmTwoFactor(u *model.User, code string) ([]string, error) {
	const count = 8
	codes := make([]string, count)
	hashes := make([][]byte, count)
	for i := range codes {
		codes[i] = rand.Text() // At least 128 bits of entropy per single-use code.
		hashes[i] = recoveryHash(codes[i])
	}
	if err := as.verifyFactor(u, repos.FactorConfirm, code, hashes); err != nil {
		return nil, err
	}
	return codes, nil
}

func (as *authService) DisableTwoFactor(u *model.User, password, code string) error {
	if !as.passwordMatches(u, password) {
		return ErrInvalidCredentials
	}
	return as.verifyFactor(u, repos.FactorDisable, code, nil)
}

func recoveryHash(code string) []byte {
	sum := sha256.Sum256([]byte(strings.ToUpper(code)))
	return sum[:]
}

func (as *authService) verifyFactor(u *model.User, action repos.FactorAction, code string, newHashes [][]byte) error {
	now := time.Now()
	code = strings.TrimSpace(code)
	check := func(sealed []byte, lastStep int64) (int64, []byte, error) {
		if len(code) != 6 {
			// Recovery codes work even if the operator lost the encryption key.
			if action != repos.FactorConfirm && len(code) >= 20 && len(code) <= 128 {
				return -1, recoveryHash(code), nil
			}
			return -1, nil, nil
		}
		seed, err := as.factorCipher.Open(nil, nil, sealed, accountBinding(u.ID))
		if err != nil {
			return -1, nil, err
		}
		current := now.Unix() / 30
		for step := current + 1; step >= current-1 && step > lastStep; step-- {
			if hmac.Equal([]byte(totpCode(seed, step)), []byte(code)) {
				return step, nil, nil
			}
		}
		return -1, nil, nil
	}
	return as.factors.Verify(u, action, now, check, newHashes)
}
