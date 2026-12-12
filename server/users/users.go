// Package users keeps the team API's user profiles: rows synced from the
// Supabase auth admin API (email, wallets, linked identities), profile
// edits and a Redis cache of the profile JSON.
package users

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

const (
	cacheTTL      = time.Hour
	supabaseCall  = 10 * time.Second
	maxAdminReply = 1 << 20
)

func cacheKey(id string) string { return "intentkit:user:" + id }

// Identity is a Supabase auth identity of a user.
type Identity struct {
	ID           string         `json:"id"`
	Provider     string         `json:"provider"`
	IdentityData map[string]any `json:"identity_data"`
}

// authUser is the Supabase admin API's user record (the fields we read).
type authUser struct {
	Email        string         `json:"email"`
	UserMetadata map[string]any `json:"user_metadata"`
	Identities   []Identity     `json:"identities"`
}

// Service syncs and serves user profiles.
type Service struct {
	env *tool.Env
	url string
	key string
}

// New returns the service. Without a Supabase URL and service role key the
// profiles are served from the database only.
func New(env *tool.Env) *Service {
	cfg := env.Config.Auth
	return &Service{env: env, url: strings.TrimRight(cfg.SupabaseURL, "/"), key: cfg.SupabaseServiceRoleKey}
}

func (s *Service) configured() bool { return s.url != "" && s.key != "" }

// fetch reads a user from the Supabase admin API.
func (s *Service) fetch(ctx context.Context, id string) (*authUser, error) {
	var u authUser
	err := tool.DoJSONWith(ctx, s.env.HTTP, tool.Request{
		URL:      s.url + "/auth/v1/admin/users/" + url.PathEscape(id),
		Headers:  map[string]string{"apikey": s.key, "Authorization": "Bearer " + s.key},
		Timeout:  supabaseCall,
		MaxBytes: maxAdminReply,
	}, &u)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// Identities returns the user's auth identities; empty when Supabase is not
// configured or unreachable (logged).
func (s *Service) Identities(ctx context.Context, id string) []Identity {
	if !s.configured() {
		return nil
	}
	u, err := s.fetch(ctx, id)
	if err != nil {
		s.env.Log.Warn("fetch supabase identities", zap.String("user", id), zap.Error(err))
		return nil
	}
	return u.Identities
}

// LinkedGoogle is a linked Google identity.
type LinkedGoogle struct {
	Email      *string `json:"email"`
	IdentityID string  `json:"identity_id"`
	Linked     bool    `json:"linked"`
}

// LinkedEVM is a linked Ethereum wallet (Sign-In with Ethereum).
type LinkedEVM struct {
	Address    string `json:"address"`
	IdentityID string `json:"identity_id"`
	Linked     bool   `json:"linked"`
}

// Linked lists the identity providers linked to a user.
type Linked struct {
	Google *LinkedGoogle `json:"google"`
	EVM    *LinkedEVM    `json:"evm"`
}

func str(m map[string]any, k string) string {
	v, _ := m[k].(string)
	return v
}

// evmAddress returns the address of an Ethereum web3 identity (a missing
// chain means Ethereum), or "".
func evmAddress(i Identity) string {
	if i.Provider != "web3" {
		return ""
	}
	if chain, ok := i.IdentityData["chain"]; ok && chain != nil && chain != "ethereum" {
		return ""
	}
	return str(i.IdentityData, "address")
}

// LinkedProviders extracts the linked Google account and EVM wallet.
func LinkedProviders(ids []Identity) Linked {
	var out Linked
	for _, i := range ids {
		switch {
		case i.Provider == "google":
			g := &LinkedGoogle{IdentityID: i.ID, Linked: true}
			if e := str(i.IdentityData, "email"); e != "" {
				g.Email = &e
			}
			out.Google = g
		case evmAddress(i) != "":
			out.EVM = &LinkedEVM{Address: evmAddress(i), IdentityID: i.ID, Linked: true}
		}
	}
	return out
}

// Patch updates the given columns of a user, creating the row when it does
// not exist yet.
func Patch(ctx context.Context, db *gorm.DB, id string, fields map[string]any) (*models.User, error) {
	return upsert(ctx, db, id, fields, nil)
}

// upsert inserts or updates a user. keep lists columns written only while
// still empty (synced defaults that must not overwrite user edits).
func upsert(ctx context.Context, db *gorm.DB, id string, fields map[string]any, keep map[string]bool) (*models.User, error) {
	now := time.Now().UTC()
	row := map[string]any{"id": id, "nft_count": 0, "created_at": now, "updated_at": now}
	set := []clause.Assignment{{Column: clause.Column{Name: "updated_at"}, Value: now}}
	for col, v := range fields {
		row[col] = v
		var value any = clause.Column{Table: "excluded", Name: col}
		if keep[col] {
			value = gorm.Expr("COALESCE(NULLIF(users." + col + ", ''), excluded." + col + ")")
		}
		set = append(set, clause.Assignment{Column: clause.Column{Name: col}, Value: value})
	}
	err := db.WithContext(ctx).Model(&models.User{}).
		Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoUpdates: set}).Create(row).Error
	if err != nil {
		return nil, err
	}
	u, err := models.GetUser(ctx, db, id)
	if err == nil && u == nil {
		err = models.ErrNotFound
	}
	return u, err
}

// Sync refreshes a user from Supabase: email, profile defaults (name and
// avatar only while unset, so user edits win), wallets and linked
// accounts. Without Supabase, or when it fails, the stored row is returned
// (created when missing).
func (s *Service) Sync(ctx context.Context, id string) (*models.User, error) {
	var au *authUser
	if s.configured() {
		var err error
		if au, err = s.fetch(ctx, id); err != nil {
			s.env.Log.Error("sync user from supabase", zap.String("user", id), zap.Error(err))
		}
	}
	if au == nil {
		u, err := models.GetUser(ctx, s.env.DB, id)
		if err != nil || u != nil {
			return u, err
		}
		return Patch(ctx, s.env.DB, id, nil)
	}

	fields := map[string]any{"synced_at": time.Now().UTC()}
	if au.Email != "" {
		fields["email"] = au.Email
	}
	meta := au.UserMetadata
	extra := map[string]any{}
	if v := str(meta, "full_name"); v != "" {
		extra["full_name"] = v
	}
	if v := str(meta, "avatar_url"); v != "" {
		extra["avatar_url"] = v
	}
	if len(extra) > 0 {
		fields["extra"] = models.NewJSONB(extra)
	}
	lp := LinkedProviders(au.Identities)
	linked := map[string]any{}
	hasGoogle, evm := lp.Google != nil, ""
	if hasGoogle {
		linked["google"] = map[string]any{"email": lp.Google.Email, "identity_id": lp.Google.IdentityID}
	}
	if lp.EVM != nil {
		evm = lp.EVM.Address
		fields["evm_wallet_address"] = evm
		linked["evm"] = map[string]any{"address": evm, "identity_id": lp.EVM.IdentityID}
	}
	fields["linked_accounts"] = models.NewJSONB(linked)
	for _, i := range au.Identities {
		if i.Provider == "web3" && str(i.IdentityData, "chain") == "solana" && str(i.IdentityData, "address") != "" {
			fields["solana_wallet_address"] = str(i.IdentityData, "address")
		}
	}
	keep := map[string]bool{}
	if name := str(meta, "full_name"); hasGoogle && name != "" {
		fields["name"], keep["name"] = name, true
	} else if len(evm) >= 10 {
		fields["name"], keep["name"] = evm[:6]+"..."+evm[len(evm)-4:], true
	}
	if avatar := str(meta, "avatar_url"); hasGoogle && avatar != "" {
		fields["avatar"], keep["avatar"] = avatar, true
	}
	return upsert(ctx, s.env.DB, id, fields, keep)
}

// Profile returns the user's profile JSON from the cache, syncing it from
// Supabase on a miss.
func (s *Service) Profile(ctx context.Context, id string) ([]byte, error) {
	if s.env.Redis != nil {
		if b, err := s.env.Redis.Get(ctx, cacheKey(id)).Bytes(); err == nil && len(b) > 0 {
			return b, nil
		} else if err != nil && !errors.Is(err, redis.Nil) {
			s.env.Log.Warn("read user cache", zap.Error(err))
		}
	}
	u, err := s.Sync(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.Cache(ctx, u)
}

// Cache stores and returns the profile JSON of u.
func (s *Service) Cache(ctx context.Context, u *models.User) ([]byte, error) {
	b, err := json.Marshal(u)
	if err != nil {
		return nil, err
	}
	if s.env.Redis != nil {
		if err := s.env.Redis.Set(ctx, cacheKey(u.ID), b, cacheTTL).Err(); err != nil {
			s.env.Log.Warn("write user cache", zap.Error(err))
		}
	}
	return b, nil
}

// Invalidate drops the cached profile.
func (s *Service) Invalidate(ctx context.Context, id string) {
	if s.env.Redis != nil {
		if err := s.env.Redis.Del(ctx, cacheKey(id)).Err(); err != nil {
			s.env.Log.Warn("invalidate user cache", zap.Error(err))
		}
	}
}
