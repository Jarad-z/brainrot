package auth

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGenerateSessionToken_HasSufficientEntropy(t *testing.T) {
	a, err := GenerateSessionToken()
	require.NoError(t, err)
	b, err := GenerateSessionToken()
	require.NoError(t, err)
	require.NotEqual(t, a, b)
	require.GreaterOrEqual(t, len(a), 32)
}

func TestHashSessionToken_Deterministic(t *testing.T) {
	tok, _ := GenerateSessionToken()
	h1 := HashSessionToken(tok)
	h2 := HashSessionToken(tok)
	require.Equal(t, h1, h2)
	require.NotEqual(t, tok, h1)
}
