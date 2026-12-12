package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadCleansValuesBeforeParsing(t *testing.T) {
	t.Setenv("PAYMENT_ENABLED", `"false"`)
	t.Setenv("MAX_STEPS", `'50'`)
	t.Setenv("OPENROUTER_API_KEY", `"sk-or"`)
	t.Setenv("CDP_API_KEY_SECRET", `"-----BEGIN-----\nkey"`)
	c, err := Load()
	require.NoError(t, err)
	assert.False(t, c.PaymentEnabled, `a quoted "false" is false`)
	assert.Equal(t, 50, c.MaxSteps)
	assert.Equal(t, "sk-or", c.LLM.OpenRouterAPIKey, "nested settings are cleaned too")
	assert.Equal(t, "-----BEGIN-----\nkey", c.Tools.CDPAPIKeySec)
}

func TestSecretsOverrideEnvBeforeParsing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DB_AUTO_MIGRATE", "true")
	t.Setenv("MAX_STEPS", `"80"`)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "db_auto_migrate"), []byte(`"false"`), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "system_prompt"), []byte(`"line1\nline2"`), 0600))
	c, err := loadConfig(dir)
	require.NoError(t, err)
	assert.False(t, c.DB.AutoMigrate)
	assert.Equal(t, "line1\nline2", c.SystemPrompt)
	assert.Equal(t, `"80"`, os.Getenv("MAX_STEPS"))
}
