package models_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/secrettest"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/secret"
)

// sealedQueries read each kind of stored credential as the database holds
// it.
var sealedQueries = []string{
	"SELECT api_key FROM team_llm_keys",
	"SELECT wallet_data FROM team_wallets WHERE name = 'w'",
	"SELECT config->>'bot_token' FROM team_channels",
	"SELECT telegram_config->>'token' FROM agents WHERE id = 'a1'",
}

// A deployment moves onto encryption: rows written before it read as they
// are until the sweep seals them, and a key rotation re-seals them.
func TestSealStoredSecrets(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	raw := func(q string) string {
		t.Helper()
		var v *string
		require.NoError(t, db.Raw(q).Scan(&v).Error, q)
		require.NotNil(t, v, q)
		return *v
	}

	// Written without a keyring: plaintext.
	require.NoError(t, models.SaveTeamLLMKey(ctx, db, &models.TeamLLMKey{TeamID: "t1", Provider: "openai", APIKey: "sk-plain", UpdatedBy: "u"}))
	require.NoError(t, models.CreateTeamWallet(ctx, db, &models.TeamWallet{TeamID: "t1", Name: "w",
		WalletProvider: models.WalletProviderNative, WalletData: `{"private_key":"abc"}`, CreatedBy: "u"}))
	require.NoError(t, models.CreateTeamWallet(ctx, db, &models.TeamWallet{TeamID: "t1", Name: "ro",
		WalletProvider: models.WalletProviderReadonly, CreatedBy: "u"}))
	require.NoError(t, db.Create(&models.TeamChannel{TeamID: "t1", ChannelType: models.ChannelSlack, Enabled: true, CreatedBy: "u",
		Config: models.NewSecretConfig(map[string]any{"workspace_id": "W1", "bot_token": "xoxb-plain"})}).Error)
	updated := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	require.NoError(t, db.Create(&models.Agent{ID: "a1", Model: "m", UpdatedAt: updated,
		TelegramConfig: models.NewSecretConfig(map[string]any{"token": "1:plain", "big": int64(9007199254740993)})}).Error)
	require.NoError(t, db.Create(&models.Agent{ID: "a2", Model: "m"}).Error)
	assert.Equal(t, "sk-plain", raw(sealedQueries[0]))

	n, err := models.SealStoredSecrets(ctx, db)
	require.NoError(t, err)
	assert.Zero(t, n, "no keyring, no sweep")

	secrettest.Use(t, "k1")
	k, err := models.GetTeamLLMKey(ctx, db, "t1", "openai")
	require.NoError(t, err)
	assert.Equal(t, models.Secret("sk-plain"), k.APIKey, "plaintext rows read before the sweep")

	n, err = models.SealStoredSecrets(ctx, db)
	require.NoError(t, err)
	assert.Equal(t, 4, n)
	for _, q := range sealedQueries {
		assert.True(t, strings.HasPrefix(raw(q), "enc:v1:k1:"), q)
	}
	assert.Equal(t, "W1", raw("SELECT config->>'workspace_id' FROM team_channels"), "settings stay as they are")
	assert.Equal(t, "9007199254740993", raw("SELECT telegram_config->>'big' FROM agents WHERE id = 'a1'"))
	var nulls int64
	require.NoError(t, db.Raw("SELECT count(*) FROM team_wallets WHERE name = 'ro' AND wallet_data IS NULL").Scan(&nulls).Error)
	assert.EqualValues(t, 1, nulls)

	// Models read plaintext; the sweep is not an edit.
	var a models.Agent
	require.NoError(t, db.Take(&a, "id = 'a1'").Error)
	assert.Equal(t, "1:plain", a.TelegramConfig.Data["token"])
	assert.True(t, a.UpdatedAt.Equal(updated), "updated_at untouched")
	var wallet models.TeamWallet
	require.NoError(t, db.Take(&wallet, "name = 'w'").Error)
	assert.Equal(t, models.Secret(`{"private_key":"abc"}`), wallet.WalletData)
	var ch models.TeamChannel
	require.NoError(t, db.Take(&ch, "team_id = 't1'").Error)
	assert.Equal(t, "xoxb-plain", ch.ConfigString("bot_token"))
	out, err := json.Marshal(ch)
	require.NoError(t, err)
	assert.NotContains(t, string(out), "xoxb-plain", "responses never carry credentials")
	assert.Contains(t, string(out), `"workspace_id":"W1"`)

	n, err = models.SealStoredSecrets(ctx, db)
	require.NoError(t, err)
	assert.Zero(t, n, "nothing left")

	// New writes are sealed; the caller's map keeps its plaintext.
	cfg := map[string]any{"token": "2:new"}
	require.NoError(t, db.Model(&models.Agent{}).Where("id = 'a2'").Update("telegram_config", models.NewSecretConfig(cfg)).Error)
	assert.Equal(t, "2:new", cfg["token"])
	assert.True(t, strings.HasPrefix(raw("SELECT telegram_config->>'token' FROM agents WHERE id = 'a2'"), "enc:v1:k1:"))

	// Rotation: k2 seals, k1 still opens until the sweep moves every row.
	secrettest.Use(t, "k2", "k1")
	n, err = models.SealStoredSecrets(ctx, db)
	require.NoError(t, err)
	assert.Equal(t, 5, n)
	for _, q := range sealedQueries {
		assert.True(t, strings.HasPrefix(raw(q), "enc:v1:k2:"), q)
	}
	secrettest.Use(t, "k2")
	k, err = models.GetTeamLLMKey(ctx, db, "t1", "openai")
	require.NoError(t, err)
	assert.Equal(t, models.Secret("sk-plain"), k.APIKey)

	// Values no listed key opens fail loudly where they are read, and are
	// left alone; a bot token that does not open keeps its row readable.
	secrettest.Use(t, "k3")
	_, err = models.GetTeamLLMKey(ctx, db, "t1", "openai")
	assert.ErrorContains(t, err, `key "k2"`)
	a = models.Agent{}
	require.NoError(t, db.Take(&a, "id = 'a1'").Error)
	token, _ := a.TelegramConfig.Data["token"].(string)
	assert.True(t, secret.IsSealed(token))
	n, err = models.SealStoredSecrets(ctx, db)
	assert.Zero(t, n)
	assert.ErrorContains(t, err, `key "k2"`)
	assert.ErrorContains(t, err, "team_wallets.wallet_data: 1 values not sealed")
	assert.True(t, secret.IsSealed(raw(sealedQueries[0])))
}

// A config written back without its credentials (as responses render it)
// keeps them; "" clears one.
func TestSecretConfigKeepSecrets(t *testing.T) {
	stored := map[string]any{"token": "1:abc", "chat": "x"}
	c := models.NewSecretConfig(map[string]any{"chat": "y"})
	c.KeepSecrets(stored)
	assert.Equal(t, map[string]any{"token": "1:abc", "chat": "y"}, c.Data)

	c = models.NewSecretConfig(map[string]any{"token": ""})
	c.KeepSecrets(stored)
	assert.Equal(t, "", c.Data["token"])

	var cleared models.SecretConfig
	cleared.KeepSecrets(stored)
	assert.Nil(t, cleared.Data, "a null config clears them")
}

func TestSealedKeys(t *testing.T) {
	ch := models.TeamChannel{Config: models.NewSecretConfig(map[string]any{
		"bot_token": "enc:v1:k9:sealed", "signing": "enc:v1:k9:sealed", "workspace_id": "W1", "n": 1,
	})}
	assert.Equal(t, []string{"bot_token", "signing"}, ch.SealedKeys(), "credentials this instance cannot open")
	assert.Empty(t, ch.ConfigString("bot_token"))
}
