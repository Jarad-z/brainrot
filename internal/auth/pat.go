package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

// Personal Access Token (PAT) — long-lived Bearer credential issued to a
// logged-in user for use by the brainrot CLI. Distinct from:
//   - session tokens (cookie-bound, 30d, browser)
//   - install tokens "bri_..." (single-use, 1h, daemon registration)
//   - runtime secrets "brt_..." (machine-bound, daemon ↔ server)
//
// PATs travel in `Authorization: Bearer brp_<32B-base64url>` and are matched
// in middleware by the "brp_" prefix before falling back to session lookup.

// PATPrefix is the public prefix used to recognise PATs in HTTP headers.
const PATPrefix = "brp_"

// PATIdentLen is the number of base64url-encoded characters kept as the
// public "identifier" (shown in UI lists, used in error messages). It is
// derived from the token bytes, not stored separately, so a leaked listing
// cannot be matched back to the secret.
const PATIdentLen = 8

// GeneratePAT returns the public token string the user must save AND the
// sha256 hex digest stored server-side. The token itself is never persisted.
func GeneratePAT() (token string, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	body := base64.RawURLEncoding.EncodeToString(b)
	token = PATPrefix + body
	hash = HashPAT(token)
	return token, hash, nil
}

// HashPAT returns the sha256 hex digest of a PAT. Same scheme as session
// tokens — fast hash, secret is high-entropy so brute-force is not the
// threat model.
func HashPAT(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// PATPublicIdent returns the short identifier shown to users in lists
// (e.g. "TFnz1XQy"). Pass either the raw PAT or just the body after the
// prefix. Empty input → empty output.
func PATPublicIdent(token string) string {
	body := strings.TrimPrefix(token, PATPrefix)
	if len(body) < PATIdentLen {
		return body
	}
	return body[:PATIdentLen]
}

// LooksLikePAT is a cheap header-time check: does this bearer string have
// the PAT shape? Used by middleware to route to PAT validation vs session.
func LooksLikePAT(token string) bool {
	return strings.HasPrefix(token, PATPrefix)
}
