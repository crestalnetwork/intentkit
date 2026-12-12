package secret_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/secrettest"
	"github.com/crestalnetwork/intentkit/server/secret"
)

func TestParseKeyring(t *testing.T) {
	k, err := secret.ParseKeyring("  ")
	require.NoError(t, err)
	assert.Nil(t, k)

	k, err = secret.ParseKeyring(secrettest.Spec("k_2", "k1"))
	require.NoError(t, err)
	assert.NotNil(t, k)

	for _, bad := range []string{
		"k1",                              // no key
		"k.1:" + secrettest.Spec("x")[2:], // bad id
		"k1:c2hvcnQ=",                     // 5 bytes
		"k1:not base64!",                  // not base64
		secrettest.Spec("k1", "k1"),       // duplicate id
		secrettest.Spec("k1") + ",",       // empty entry
	} {
		_, err := secret.ParseKeyring(bad)
		assert.Error(t, err, bad)
	}
}

func TestSealOpen(t *testing.T) {
	// Without a keyring values stay as they are, and sealed ones cannot open.
	assert.False(t, secret.Enabled())
	assert.Equal(t, "plain", secret.Seal("plain"))
	assert.False(t, secret.Stale("plain"), "nothing is stale without a keyring")

	secrettest.Use(t, "k1")
	sealed := secret.Seal("sk-test")
	assert.True(t, strings.HasPrefix(sealed, "enc:v1:k1:"))
	assert.NotEqual(t, sealed, secret.Seal("sk-test"), "random nonces")
	assert.NotContains(t, sealed, "sk-test")
	plain, err := secret.Open(sealed)
	require.NoError(t, err)
	assert.Equal(t, "sk-test", plain)

	assert.Equal(t, "", secret.Seal(""), "empty stays empty, so SQL can test for it")
	plain, err = secret.Open("legacy plaintext")
	require.NoError(t, err)
	assert.Equal(t, "legacy plaintext", plain, "plaintext from before encryption reads as is")

	// Input is never trusted to be ciphertext: sealing a sealed value wraps it.
	twice, err := secret.Open(secret.Seal(sealed))
	require.NoError(t, err)
	assert.Equal(t, sealed, twice)

	tampered := sealed[:len(sealed)-2] + "AA"
	_, err = secret.Open(tampered)
	assert.ErrorContains(t, err, "does not decrypt")
	_, err = secret.Open("enc:v1:k9:AAAA")
	assert.ErrorContains(t, err, `key "k9"`)
	_, err = secret.Open("enc:v1:nokey")
	assert.Error(t, err)

	plain, err = secret.Sealed(sealed).Open()
	require.NoError(t, err)
	assert.Equal(t, "sk-test", plain)

	secret.Use(nil)
	_, err = secret.Open(sealed)
	assert.ErrorIs(t, err, secret.ErrNoKey)
}

func TestRotation(t *testing.T) {
	secrettest.Use(t, "k1")
	old := secret.Seal("token")
	assert.False(t, secret.Stale(old))
	assert.True(t, secret.Stale("token"))
	assert.Equal(t, "enc:v1:k1:", secret.CurrentPrefix())

	secrettest.Use(t, "k2", "k1")
	assert.True(t, secret.Stale(old), "sealed under a retired key")
	plain, err := secret.Open(old)
	require.NoError(t, err)
	assert.Equal(t, "token", plain, "old keys still open")
	next, err := secret.Reseal(old)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(next, "enc:v1:k2:"))
	assert.False(t, secret.Stale(next))

	secrettest.Use(t, "k2")
	plain, err = secret.Open(next)
	require.NoError(t, err)
	assert.Equal(t, "token", plain)
}
