package auth

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHashAndVerify_RoundTrips(t *testing.T) {
	hash, err := HashPassword("hunter2")
	require.NoError(t, err)
	require.NotEqual(t, "hunter2", hash)
	require.NoError(t, VerifyPassword(hash, "hunter2"))
}

func TestVerify_WrongPasswordReturnsError(t *testing.T) {
	hash, err := HashPassword("hunter2")
	require.NoError(t, err)
	require.Error(t, VerifyPassword(hash, "hunter3"))
}

func TestHashPassword_RejectsEmpty(t *testing.T) {
	_, err := HashPassword("")
	require.Error(t, err)
}
