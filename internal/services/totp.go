package services

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strconv"
)

// Derive a separate AES-256 key rather than using the JWT signing key directly.
// The instance secret is already a high-entropy key; HMAC acts as a PRF.
func totpCipher(instanceSecret []byte) cipher.AEAD {
	derive := hmac.New(sha256.New, instanceSecret)
	derive.Write([]byte("blkhole/totp/aes-256-gcm/v1"))
	block, err := aes.NewCipher(derive.Sum(nil))
	if err != nil {
		panic(err)
	} // SHA-256 always yields a valid 32-byte AES key.
	a, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err)
	} // The block is AES; nonce generation is handled by Go.
	return a
}

func accountBinding(id int) []byte { return []byte(strconv.Itoa(id)) }

// RFC 6238 (SHA-1, 30-second steps, six digits) with RFC 4226 dynamic truncation.
func totpCode(secret []byte, step int64) string {
	mac := hmac.New(sha1.New, secret)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(step)))
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 15
	n := binary.BigEndian.Uint32(sum[offset:]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1000000)
}
