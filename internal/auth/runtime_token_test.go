package auth

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRuntimeSecret_HashRoundTrip(t *testing.T) {
	secret, err := GenerateRuntimeSecret()
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(secret, "brt_"))

	hash, err := HashRuntimeSecret(secret)
	require.NoError(t, err)
	require.NoError(t, VerifyRuntimeSecret(hash, secret))
	require.Error(t, VerifyRuntimeSecret(hash, "wrong"))
}
