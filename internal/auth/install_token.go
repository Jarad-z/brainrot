package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
)

// GenerateInstallToken returns a single-use, prefixed install token.
// The "bri_" prefix makes the token recognizable in logs/UIs.
func GenerateInstallToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "bri_" + hex.EncodeToString(b), nil
}

// HashInstallToken returns the sha256 hex digest of the install token.
// We store the hash, not the token, so a DB leak doesn't yield bearer creds.
func HashInstallToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}
