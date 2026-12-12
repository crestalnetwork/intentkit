// Package secrettest turns credential encryption on for a test.
package secrettest

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/crestalnetwork/intentkit/server/secret"
)

// Spec returns an ENCRYPTION_KEYS value of the given key ids, the first
// sealing. Each id always gets the same key.
func Spec(ids ...string) string {
	entries := make([]string, len(ids))
	for i, id := range ids {
		key := sha256.Sum256([]byte(id))
		entries[i] = id + ":" + base64.StdEncoding.EncodeToString(key[:])
	}
	return strings.Join(entries, ",")
}

// Use makes a keyring of ids the process keyring until the test ends.
// Tests using it must not run in parallel.
func Use(t testing.TB, ids ...string) {
	t.Helper()
	k, err := secret.ParseKeyring(Spec(ids...))
	if err != nil {
		t.Fatal(err)
	}
	secret.Use(k)
	t.Cleanup(func() { secret.Use(nil) })
}
