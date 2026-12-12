package users

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/tool"
)

func TestLinkedProviders(t *testing.T) {
	l := LinkedProviders([]Identity{
		{ID: "g1", Provider: "google", IdentityData: map[string]any{"email": "a@b.c"}},
		{ID: "w1", Provider: "web3", IdentityData: map[string]any{"chain": "solana", "address": "So1"}},
		{ID: "w2", Provider: "web3", IdentityData: map[string]any{"address": "0xabc"}},
	})
	require.NotNil(t, l.Google)
	assert.Equal(t, "a@b.c", *l.Google.Email)
	require.NotNil(t, l.EVM)
	assert.Equal(t, LinkedEVM{Address: "0xabc", IdentityID: "w2", Linked: true}, *l.EVM)
	assert.Equal(t, Linked{}, LinkedProviders(nil))
}

func TestSync(t *testing.T) {
	db := testdb.New(t)
	identities := []map[string]any{
		{"id": "g1", "provider": "google", "identity_data": map[string]any{"email": "ann@example.com"}},
		{"id": "w1", "provider": "web3", "identity_data": map[string]any{"chain": "ethereum", "address": "0x1234567890abcdef"}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/auth/v1/admin/users/u1", r.URL.Path)
		assert.Equal(t, "Bearer svc", r.Header.Get("Authorization"))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"email":         "ann@example.com",
			"user_metadata": map[string]any{"full_name": "Ann", "avatar_url": "https://img/ann.png"},
			"identities":    identities,
		})
	}))
	defer srv.Close()
	env := &tool.Env{
		Config: &config.Config{Auth: config.Auth{SupabaseURL: srv.URL + "/", SupabaseServiceRoleKey: "svc"}},
		DB:     db, HTTP: srv.Client(), Log: zap.NewNop(),
	}
	s := New(env)
	ctx := context.Background()

	// A user with an edited name keeps it.
	_, err := Patch(ctx, db, "u1", map[string]any{"name": "Annie"})
	require.NoError(t, err)
	u, err := s.Sync(ctx, "u1")
	require.NoError(t, err)
	assert.Equal(t, "Annie", *u.Name)
	assert.Equal(t, "https://img/ann.png", *u.Avatar)
	assert.Equal(t, "ann@example.com", *u.Email)
	assert.Equal(t, "0x1234567890abcdef", *u.EVMWalletAddress)
	assert.Equal(t, map[string]any{"full_name": "Ann", "avatar_url": "https://img/ann.png"}, u.Extra.Data)
	assert.Contains(t, u.LinkedAccounts.Data, "google")
	assert.Contains(t, u.LinkedAccounts.Data, "evm")
	assert.NotNil(t, u.SyncedAt)

	// A new user takes the Google profile name.
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"user_metadata": map[string]any{"full_name": "Ben"}, "identities": identities[:1]})
	})
	u, err = s.Sync(ctx, "u2")
	require.NoError(t, err)
	assert.Equal(t, "Ben", *u.Name)

	ids := s.Identities(ctx, "u2")
	require.Len(t, ids, 1)
	assert.Equal(t, "google", ids[0].Provider)

	// Supabase failures fall back to the stored row.
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	u, err = s.Sync(ctx, "u2")
	require.NoError(t, err)
	assert.Equal(t, "Ben", *u.Name)
	assert.Empty(t, s.Identities(ctx, "u2"))

	b, err := s.Profile(ctx, "u3")
	require.NoError(t, err)
	assert.Contains(t, string(b), `"id":"u3"`)
}
