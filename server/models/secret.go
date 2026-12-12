package models

import (
	"cmp"
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/crestalnetwork/intentkit/server/secret"
)

// Secret is a credential in a text column, sealed at rest: Value seals it
// and Scan opens it, so it is plaintext in memory only. The empty secret
// is NULL.
type Secret string

// Scan implements sql.Scanner.
func (s *Secret) Scan(src any) error {
	var v string
	switch x := src.(type) {
	case nil:
	case string:
		v = x
	case []byte:
		v = string(x)
	default:
		return fmt.Errorf("Secret: unsupported source %T", src)
	}
	plain, err := secret.Open(v)
	if err != nil {
		return err
	}
	*s = Secret(plain)
	return nil
}

// Value implements driver.Valuer.
func (s Secret) Value() (driver.Value, error) {
	if s == "" {
		return nil, nil
	}
	return secret.Seal(string(s)), nil
}

// GormDataType tells GORM the column type.
func (Secret) GormDataType() string { return "varchar" }

// secretConfigFields are the fields of a SecretConfig holding credentials:
// bot tokens, and the token that binds a chat to a team (looked up by its
// hash, BindTokenHashField).
var secretConfigFields = []string{"token", "bot_token", "bind_token"}

// BindTokenHashField is the config field holding the SHA-256 (hex) of the
// bind token, which lookups match: the token itself is sealed.
const BindTokenHashField = "bind_token_sha256"

// SecretConfig is a jsonb object of settings some of which are credentials
// (secretConfigFields): Value seals those fields and Scan opens them, so
// they are plaintext in memory only, and MarshalJSON leaves them out, so
// no response (or model context) carries them. A field Scan cannot open (its key is
// not configured) stays sealed rather than failing the whole row: the
// row's other data still reads, and only the credential's use fails. SQL
// projecting such a field (config->>'token') reads it sealed and must open
// it (secret.Sealed).
type SecretConfig struct {
	JSONB[map[string]any]
}

// NewSecretConfig wraps m as a valid value.
func NewSecretConfig(m map[string]any) SecretConfig {
	return SecretConfig{NewJSONB(m)}
}

// Scan implements sql.Scanner.
func (c *SecretConfig) Scan(src any) error {
	if err := c.JSONB.Scan(src); err != nil {
		return err
	}
	for _, k := range secretConfigFields {
		if v, ok := c.Data[k].(string); ok {
			if plain, err := secret.Open(v); err == nil {
				c.Data[k] = plain
			}
		}
	}
	return nil
}

// Value implements driver.Valuer.
func (c SecretConfig) Value() (driver.Value, error) {
	if !c.Valid || c.Data == nil {
		return c.JSONB.Value()
	}
	// The caller's map keeps its plaintext.
	m := maps.Clone(c.Data)
	for _, k := range secretConfigFields {
		if v, ok := m[k].(string); ok {
			m[k] = secret.Seal(v)
		}
	}
	return NewJSONB(m).Value()
}

// MarshalJSON renders the config without its credential fields.
func (c SecretConfig) MarshalJSON() ([]byte, error) {
	if c.Data == nil {
		return c.JSONB.MarshalJSON()
	}
	m := maps.Clone(c.Data)
	for _, k := range secretConfigFields {
		delete(m, k)
	}
	return NewJSONB(m).MarshalJSON()
}

// KeepSecrets copies the credentials of prev that c does not set. A
// client writing back a config it read (without credentials) keeps them
// by leaving them out, and clears one by sending "".
func (c *SecretConfig) KeepSecrets(prev map[string]any) {
	if !c.Valid || c.Data == nil {
		return
	}
	for _, k := range secretConfigFields {
		if _, set := c.Data[k]; !set {
			if v, ok := prev[k]; ok {
				c.Data[k] = v
			}
		}
	}
}

// secretColumn is a column of credentials: the whole (text) value, or
// the given fields of a jsonb object.
type secretColumn struct {
	table, column string
	keys          []string // primary key columns
	fields        []string // nil for a text column
}

// secretColumns lists every column of a Secret or SecretConfig field, so
// the sweep seals their plaintext and re-seals them on key rotation (a
// test checks the list against the model types).
var secretColumns = []secretColumn{
	{table: "team_llm_keys", column: "api_key", keys: []string{"team_id", "provider"}},
	{table: "team_wallets", column: "wallet_data", keys: []string{"id"}},
	{table: "team_channels", column: "config", keys: []string{"team_id", "channel_type"}, fields: secretConfigFields},
	{table: "agents", column: "telegram_config", keys: []string{"id"}, fields: secretConfigFields},
	{table: "agents", column: "discord_config", keys: []string{"id"}, fields: secretConfigFields},
}

// SealStoredSecrets seals every stored credential that is plaintext or
// sealed under a key other than the primary one, and returns how many it
// sealed: it moves a deployment onto encryption and completes key
// rotations. A value is replaced only if unchanged since it was read, so
// concurrent writes win; updated_at is left alone, as the content is the
// same. Values it cannot open are left for the next sweep and reported in
// the error. Without a keyring it does nothing.
func SealStoredSecrets(ctx context.Context, db *gorm.DB) (int, error) {
	if !secret.Enabled() {
		return 0, nil
	}
	sealed := 0
	var errs []error
	for _, sc := range secretColumns {
		if sc.fields == nil {
			errs = append(errs, sealValues(ctx, db, sc, sc.column, sc.column+" = ?", &sealed))
			continue
		}
		for _, f := range sc.fields {
			errs = append(errs, sealValues(ctx, db, sc, sc.column+"->>'"+f+"'",
				sc.column+" = jsonb_set("+sc.column+", '{"+f+"}', to_jsonb(?::text))", &sealed))
		}
	}
	return sealed, errors.Join(errs...)
}

// sealValues seals the stale values that expr reads from sc's table,
// writing each with set.
func sealValues(ctx context.Context, db *gorm.DB, sc secretColumn, expr, set string, sealed *int) error {
	var rows []map[string]any
	err := db.WithContext(ctx).Raw("SELECT "+strings.Join(sc.keys, ", ")+", "+expr+" AS value FROM "+sc.table+
		" WHERE "+expr+" <> '' AND NOT starts_with("+expr+", ?)", secret.CurrentPrefix()).Scan(&rows).Error
	if err != nil {
		return fmt.Errorf("%s.%s: %w", sc.table, expr, err)
	}
	where := make([]string, len(sc.keys))
	for i, k := range sc.keys {
		where[i] = k + " = ?"
	}
	update := "UPDATE " + sc.table + " SET " + set + " WHERE " + strings.Join(where, " AND ") + " AND " + expr + " = ?"
	// Failed and slow statements are logged with their values, which
	// include the plaintext being sealed.
	quiet := db.WithContext(ctx).Session(&gorm.Session{Logger: logger.Discard})
	failed := 0
	var first error
	for _, row := range rows {
		old, _ := row["value"].(string)
		next, err := secret.Reseal(old)
		if err != nil {
			failed++
			first = cmp.Or(first, err)
			continue
		}
		args := []any{next}
		for _, k := range sc.keys {
			args = append(args, row[k])
		}
		res := quiet.Exec(update, append(args, old)...)
		if res.Error != nil {
			return fmt.Errorf("%s.%s: %w", sc.table, expr, res.Error)
		}
		*sealed += int(res.RowsAffected)
	}
	if failed > 0 {
		return fmt.Errorf("%s.%s: %d values not sealed: %w", sc.table, expr, failed, first)
	}
	return nil
}
