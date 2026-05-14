package auth

import (
	"crypto/rand"
	"encoding/hex"

	"golang.org/x/crypto/bcrypt"
)

// Runtime secrets are bcrypt-hashed because they are long-lived bearer creds
// (sent on every daemon HTTP request). bcrypt slows down brute-force on a
// stolen DB, at the cost of ~ms-per-verify.
func GenerateRuntimeSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "brt_" + hex.EncodeToString(b), nil
}

func HashRuntimeSecret(secret string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(secret), 12)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

func VerifyRuntimeSecret(hash, secret string) error {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(secret))
}
