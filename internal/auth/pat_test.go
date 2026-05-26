package auth

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPAT_Generate_Unique(t *testing.T) {
	a, ah, err := GeneratePAT()
	require.NoError(t, err)
	b, bh, err := GeneratePAT()
	require.NoError(t, err)
	require.NotEqual(t, a, b)
	require.NotEqual(t, ah, bh)
	require.True(t, strings.HasPrefix(a, PATPrefix))
	require.True(t, LooksLikePAT(a))
}

func TestPAT_Hash_Stable(t *testing.T) {
	tok, hash, err := GeneratePAT()
	require.NoError(t, err)
	require.Equal(t, hash, HashPAT(tok))
	require.NotEqual(t, tok, hash)
}

func TestPAT_PublicIdent(t *testing.T) {
	tok, _, err := GeneratePAT()
	require.NoError(t, err)
	ident := PATPublicIdent(tok)
	require.Len(t, ident, PATIdentLen)
	// Ident must be a substring of the body and not contain the prefix.
	require.False(t, strings.Contains(ident, PATPrefix))
	require.True(t, strings.HasPrefix(tok, PATPrefix+ident))
}

func TestPAT_LooksLikePAT(t *testing.T) {
	require.True(t, LooksLikePAT("brp_abc"))
	require.False(t, LooksLikePAT("bri_abc"))    // install token, not PAT
	require.False(t, LooksLikePAT("brt_abc"))    // runtime secret, not PAT
	require.False(t, LooksLikePAT("session123")) // session token, not PAT
	require.False(t, LooksLikePAT(""))
}
