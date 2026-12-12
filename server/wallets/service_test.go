package wallets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/hack-fan/x/xerr"
	"github.com/labstack/echo/v5"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/internal/secrettest"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/secret"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// walletToolset is a wallet toolset registered for the delete guard.
const walletToolset = "wallets_test_wallet_toolset"

func init() {
	tool.Register(&tool.Toolset{Name: walletToolset, Wallet: true})
}

func newService(t *testing.T) (*Manager, *gorm.DB, *tool.Env) {
	t.Helper()
	db := testdb.New(t)
	env := &tool.Env{DB: db, Log: zap.NewNop()}
	return New(env), db, env
}

func readonly(t *testing.T, m *Manager, team, name string) *models.TeamWallet {
	t.Helper()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	w, err := m.Create(context.Background(), team, "user-1", CreateInput{Name: name, Provider: "readonly",
		ReadonlyAddress: strings.ToLower(crypto.PubkeyToAddress(key.PublicKey).Hex())})
	require.NoError(t, err)
	return w
}

func TestServiceCreate(t *testing.T) {
	secrettest.Use(t, "k1")
	ctx := context.Background()
	m, db, _ := newService(t)

	w := readonly(t, m, "team-1", "watch")
	assert.Equal(t, "readonly", w.WalletProvider)
	assert.Equal(t, "base-mainnet", w.Network())
	assert.Equal(t, common.HexToAddress(w.Address()).Hex(), w.Address(), "stored checksummed")
	assert.False(t, w.CreatedAt.IsZero())

	list, err := models.ListTeamWallets(ctx, db, "team-1")
	require.NoError(t, err)
	require.Len(t, list, 1)
	other, err := models.ListTeamWallets(ctx, db, "team-2")
	require.NoError(t, err)
	assert.Empty(t, other)

	_, err = m.Create(ctx, "team-1", "u", CreateInput{Name: "x", Provider: "readonly"})
	assert.True(t, xerr.Is(err, "ReadonlyAddressRequired"))
	_, err = m.Create(ctx, "team-1", "u", CreateInput{Name: "x", Provider: "readonly", ReadonlyAddress: "0xwatch"})
	assert.True(t, xerr.Is(err, "InvalidAddress"))
	_, err = m.Create(ctx, "team-1", "u", CreateInput{Name: "x", Provider: "bitcoin"})
	assert.True(t, xerr.Is(err, "UnsupportedWalletProvider"))
	_, err = m.Create(ctx, "team-1", "u", CreateInput{Name: "x", Provider: "native", NetworkID: "solana"})
	assert.True(t, xerr.Is(err, "BadNetworkID"))
	_, err = m.Create(ctx, "team-1", "u", CreateInput{Name: "watch", Provider: "native"})
	assert.True(t, xerr.Is(err, "WalletNameTaken"))

	n, err := m.Create(ctx, "team-1", "u", CreateInput{Name: "hot", Provider: "native", NetworkID: "ethereum-mainnet"})
	require.NoError(t, err)
	assert.Equal(t, "ethereum-mainnet", n.Network())
	var p nativePayload
	ok, err := n.DecodeWalletData(&p)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, n.Address(), p.Address)
	assert.Len(t, p.PrivateKey, 64, "hex without 0x, as Python writes it")
	key, err := parsePrivateKey(p.PrivateKey)
	require.NoError(t, err)
	assert.Equal(t, p.Address, crypto.PubkeyToAddress(key.PublicKey).Hex())
	out, err := json.Marshal(n)
	require.NoError(t, err)
	assert.NotContains(t, string(out), "wallet_data")
	assert.NotContains(t, string(out), p.PrivateKey)
	var stored string
	require.NoError(t, db.Raw("SELECT wallet_data FROM team_wallets WHERE id = ?", n.ID).Scan(&stored).Error)
	assert.True(t, secret.IsSealed(stored), "the key is stored encrypted")
	opened, err := models.GetTeamWallet(ctx, db, n.ID)
	require.NoError(t, err)
	assert.Equal(t, n.WalletData, opened.WalletData)

	// Provider credentials missing.
	_, err = m.Create(ctx, "team-1", "u", CreateInput{Name: "c", Provider: "cdp"})
	assert.True(t, xerr.Is(err, "CdpNotConfigured"))
	_, err = m.Create(ctx, "team-1", "u", CreateInput{Name: "p", Provider: "privy"})
	assert.True(t, xerr.Is(err, "PrivyConfigError"))
	// Privy wallets need a Privy-authenticated creator or team owner.
	m.privy = &privyClient{}
	_, err = m.Create(ctx, "team-1", "u", CreateInput{Name: "p", Provider: "safe"})
	assert.True(t, xerr.Is(err, "PrivyUserIdMissing"))
}

func TestServicePrivyWallet(t *testing.T) {
	ctx := context.Background()
	m, _, _ := newService(t)
	c, stub, _ := newPrivyTest(t)
	m.privy = c
	m.rpc.resolver.infuraKey = "test" // opening a wallet needs an RPC URL; nothing dials it

	w, err := m.Create(ctx, "team-1", "did:privy:creator", CreateInput{Name: "p", Provider: "privy", NetworkID: "base-sepolia"})
	require.NoError(t, err)
	assert.Equal(t, crypto.PubkeyToAddress(stub.key.PublicKey).Hex(), w.Address())
	q := stub.reqs[0].body
	assert.Equal(t, []any{"did:privy:creator"}, q["user_ids"])
	assert.Len(t, q["public_keys"], 1)
	assert.Equal(t, "intentkit:wallet:"+w.ID, q["display_name"])
	var data map[string]any
	_, err = w.DecodeWalletData(&data)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"privy_wallet_id": "w_1", "privy_wallet_address": w.Address(),
		"owner_key_quorum_id": "kq_1", "network_id": "base-sepolia", "provider": "privy", "status": "created"}, data)

	// The privy wallet signs through Privy.
	pw, err := m.Open(ctx, w)
	require.NoError(t, err)
	assert.Equal(t, w.Address(), pw.Address().Hex())
	sig, err := pw.SignMessage(ctx, []byte("hi"))
	require.NoError(t, err)
	assert.Equal(t, pw.Address(), recoverAddr(t, MessageHash([]byte("hi")), sig))
}

func TestServiceUpdateDelete(t *testing.T) {
	ctx := context.Background()
	m, db, _ := newService(t)
	w := readonly(t, m, "team-1", "main")
	other := readonly(t, m, "team-1", "other")

	renamed, err := m.Update(ctx, "team-1", w.ID, ptr("new-name"), nil)
	require.NoError(t, err)
	assert.Equal(t, "new-name", renamed.Name)
	assert.True(t, renamed.UpdatedAt.After(w.UpdatedAt) || renamed.UpdatedAt.Equal(w.UpdatedAt))

	moved, err := m.Update(ctx, "team-1", w.ID, nil, ptr("ethereum-mainnet"))
	require.NoError(t, err)
	assert.Equal(t, "ethereum-mainnet", moved.Network())
	assert.Equal(t, "new-name", moved.Name)

	_, err = m.Update(ctx, "team-1", w.ID, ptr("other"), nil)
	assert.True(t, xerr.Is(err, "WalletNameTaken"))
	_, err = m.Update(ctx, "team-2", w.ID, ptr("x"), nil)
	assert.True(t, xerr.Is(err, "WalletNotFound"))

	// Safe/Privy wallets are bound to their chain; the current network is a no-op.
	safe := &models.TeamWallet{TeamID: "team-1", Name: "safe", WalletProvider: "safe", CreatedBy: "u",
		EVMWalletAddress: ptr(vecSafe.Hex())}
	require.NoError(t, models.CreateTeamWallet(ctx, db, safe))
	_, err = m.Update(ctx, "team-1", safe.ID, nil, ptr("ethereum-mainnet"))
	assert.True(t, xerr.Is(err, "WalletNetworkImmutable"))
	_, err = m.Update(ctx, "team-1", safe.ID, nil, ptr("base-mainnet"))
	assert.NoError(t, err)

	_, err = m.SetSpendingLimit(ctx, "team-1", w.ID, vecUSDC.Hex(), decimal.NewFromInt(1))
	assert.True(t, xerr.Is(err, "SafeWalletRequired"))

	require.NoError(t, m.Delete(ctx, "team-1", other.ID))
	require.NoError(t, m.Delete(ctx, "team-1", safe.ID))
	assert.True(t, xerr.Is(m.Delete(ctx, "team-1", other.ID), "WalletNotFound"))

	// The last wallet is kept while a live agent has a wallet toolset.
	agent := models.Agent{ID: "a1", Name: ptr("Trader"), TeamID: ptr("team-1"), Model: "m",
		Toolsets: models.NewJSONB([]string{"web", walletToolset})}
	require.NoError(t, db.Create(&agent).Error)
	err = m.Delete(ctx, "team-1", w.ID)
	assert.True(t, xerr.Is(err, "WalletRequiredByAgents"))
	assert.Contains(t, err.Error(), "Trader")
	require.NoError(t, db.Model(&agent).Update("archived_at", gorm.Expr("now()")).Error)
	require.NoError(t, m.Delete(ctx, "team-1", w.ID))
	left, err := models.ListTeamWallets(ctx, db, "team-1")
	require.NoError(t, err)
	assert.Empty(t, left)

	// Teamless agents guard the system team's last wallet.
	sys := readonly(t, m, models.SystemID, "sys")
	require.NoError(t, db.Create(&models.Agent{ID: "a2", Model: "m", Toolsets: models.NewJSONB([]string{walletToolset})}).Error)
	assert.True(t, xerr.Is(m.Delete(ctx, models.SystemID, sys.ID), "WalletRequiredByAgents"))
}

func TestScopeResolution(t *testing.T) {
	ctx := context.Background()
	m, db, env := newService(t)
	w := readonly(t, m, "team-1", "main")
	sys := readonly(t, m, models.SystemID, "sys")
	s := &tool.Scope{Agent: &models.Agent{ID: "a", TeamID: ptr("team-1")}, IsOwnTeam: true, Env: env}

	got, err := m.Lookup(ctx, s.AgentTeamID(), strings.ToUpper(w.Address()[2:]))
	assert.True(t, xerr.Is(err, "WalletNotFound"), "the 0x prefix is part of the address")
	assert.Nil(t, got)
	got, err = m.Lookup(ctx, s.AgentTeamID(), "0x"+strings.ToUpper(w.Address()[2:]))
	require.NoError(t, err)
	assert.Equal(t, w.ID, got.ID)
	_, err = m.Lookup(ctx, s.AgentTeamID(), sys.Address())
	assert.True(t, xerr.Is(err, "WalletNotFound"), "another team's wallet")

	// Readonly wallets resolve for reads but never sign.
	_, err = m.ForScope(ctx, s, w.Address())
	assert.True(t, xerr.Is(err, "ReadonlyWalletNotSupported"))
	guest := *s
	guest.IsOwnTeam = false
	_, err = m.ForScope(ctx, &guest, w.Address())
	assert.ErrorIs(t, err, ErrSigningNotAllowed)

	// Teamless agents use the system team's wallets.
	teamless := &tool.Scope{Agent: &models.Agent{ID: "b"}, IsOwnTeam: true, Env: env}
	got, err = m.Lookup(ctx, teamless.AgentTeamID(), sys.Address())
	require.NoError(t, err)
	assert.Equal(t, sys.ID, got.ID)

	section, err := PromptSection(ctx, db, "team-1")
	require.NoError(t, err)
	assert.Equal(t, "## Team Wallets\n\n"+
		"Your team owns the following crypto wallets. Wallet-operating tools take a `wallet_address` argument — "+
		"pass the address of the wallet you want to use. Ask the user which wallet to use when it is unclear.\n\n"+
		"- main: `"+w.Address()+"` (provider: readonly, network: base-mainnet)\n\n"+
		"Each wallet operates on its own network shown above. On-chain reads work anywhere, but transactions "+
		"and signing are only permitted when you are serving your own team.\n", section)
	empty, err := PromptSection(ctx, db, "team-9")
	require.NoError(t, err)
	assert.Empty(t, empty)
}

// errorHandler renders xerr errors like the API server.
func errorHandler(c *echo.Context, err error) {
	if e, ok := xerr.As(err); ok {
		_ = c.JSON(e.StatusCode(), map[string]string{"error": e.Key, "msg": e.Message})
		return
	}
	_ = c.JSON(http.StatusInternalServerError, map[string]string{"error": "ServerError", "msg": err.Error()})
}

func TestAPI(t *testing.T) {
	_, _, env := newService(t)
	e := echo.New()
	e.HTTPErrorHandler = errorHandler
	RegisterLocal(e.Group(""), env)
	allow := func(next echo.HandlerFunc) echo.HandlerFunc { return next }
	deny := func(echo.HandlerFunc) echo.HandlerFunc {
		return func(*echo.Context) error { return xerr.New(http.StatusForbidden, "NotTeamAdmin", "admin only") }
	}
	RegisterTeam(e.Group("/teams/:team_id"), env, allow, deny,
		func(c *echo.Context) (string, string) { return "user-1", c.Param("team_id") })

	do := func(method, path, body string) (int, map[string]any) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, created := do(http.MethodPost, "/wallets",
		`{"name":"watch","wallet_provider":"readonly","readonly_address":"0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"}`)
	require.Equal(t, http.StatusCreated, code, created)
	assert.Equal(t, models.SystemID, created["team_id"])
	assert.Equal(t, vecUSDC.Hex(), created["evm_wallet_address"])
	assert.NotContains(t, created, "wallet_data")
	id := created["id"].(string)

	code, out := do(http.MethodPost, "/wallets", `{"name":"","wallet_provider":"native"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, code, out)
	code, out = do(http.MethodPost, "/wallets", `{"name":"n","wallet_provider":"native","default_network_id":"solana"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, code, out)
	code, out = do(http.MethodPost, "/wallets", `{"name":"n","wallet_provider":"native","weekly_spending_limit":-1}`)
	assert.Equal(t, http.StatusUnprocessableEntity, code, out)
	code, out = do(http.MethodPost, "/wallets", `{"name":"n","wallet_provider":"nope"}`)
	assert.Equal(t, http.StatusBadRequest, code, out)
	assert.Equal(t, "UnsupportedWalletProvider", out["error"])

	req := httptest.NewRequest(http.MethodGet, "/wallets", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	var list []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list, 1)

	code, out = do(http.MethodPatch, "/wallets/"+id, `{"name":"renamed","default_network_id":"base-sepolia"}`)
	require.Equal(t, http.StatusOK, code, out)
	assert.Equal(t, "renamed", out["name"])
	assert.Equal(t, "base-sepolia", out["default_network_id"])

	code, _ = do(http.MethodDelete, "/wallets/missing", "")
	assert.Equal(t, http.StatusNotFound, code)
	code, _ = do(http.MethodDelete, "/wallets/"+id, "")
	assert.Equal(t, http.StatusNoContent, code)

	// Team routes: members list, admins mutate.
	code, _ = do(http.MethodPost, "/teams/t1/wallets", `{"name":"x","wallet_provider":"native"}`)
	assert.Equal(t, http.StatusForbidden, code)
	req = httptest.NewRequest(http.MethodGet, "/teams/t1/wallets", nil)
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `[]`, rec.Body.String())
}
