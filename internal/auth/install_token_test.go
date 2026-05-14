package auth

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInstallToken_Generate_Unique(t *testing.T) {
	a, err := GenerateInstallToken()
	require.NoError(t, err)
	b, err := GenerateInstallToken()
	require.NoError(t, err)
	require.NotEqual(t, a, b)
	require.GreaterOrEqual(t, len(a), 32)
	require.True(t, strings.HasPrefix(a, "bri_"))
}

func TestInstallToken_Hash_Stable(t *testing.T) {
	tok, _ := GenerateInstallToken()
	require.Equal(t, HashInstallToken(tok), HashInstallToken(tok))
	require.NotEqual(t, tok, HashInstallToken(tok))
}
