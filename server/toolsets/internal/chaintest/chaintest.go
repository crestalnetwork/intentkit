// Package chaintest runs wallet toolsets on go-ethereum's simulated chain in
// tests: a funded native team wallet, a client that mines every broadcast
// transaction, the mock contracts of Mocks.sol, and the onchain seams
// pointed at the wallet so no database is needed.
package chaintest

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient/simulated"
	"github.com/ethereum/go-ethereum/params"
	"github.com/rs/xid"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// TeamID is the team of tooltest.Context's agent.
const TeamID = "team1"

// Config configures New.
type Config struct {
	// Env defaults to tooltest.Env. Set its DB before New for tests that
	// resolve wallets through the database.
	Env *tool.Env
	// NetworkID defaults to a unique id; tests of network-bound tools use a
	// real id ("base-sepolia") to stand in for that network.
	NetworkID string
	// Alloc adds genesis accounts (mock contracts).
	Alloc types.GenesisAlloc
	// Provider is the wallet provider the seams report (default native).
	Provider string
}

// Chain is a simulated chain (chain id 1337) with one funded native wallet.
type Chain struct {
	Backend  *simulated.Backend
	Client   wallets.Client
	Key      *ecdsa.PrivateKey
	Addr     common.Address
	Net      *wallets.Network
	Env      *tool.Env
	Manager  *wallets.Manager
	Provider string
}

// Funds is the genesis balance of the wallet: 1000 ETH.
var Funds = new(big.Int).Mul(big.NewInt(1000), big.NewInt(params.Ether))

// New starts a chain and binds it to the environment's wallet manager.
func New(t testing.TB, cfg Config) *Chain {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	addr := crypto.PubkeyToAddress(key.PublicKey)
	alloc := types.GenesisAlloc{addr: {Balance: Funds}}
	for a, acc := range cfg.Alloc {
		if acc.Balance == nil {
			acc.Balance = new(big.Int)
		}
		alloc[a] = acc
	}
	b := simulated.NewBackend(alloc)
	t.Cleanup(func() { _ = b.Close() })
	if cfg.Env == nil {
		cfg.Env = tooltest.Env(t)
	}
	if cfg.NetworkID == "" {
		cfg.NetworkID = "sim-" + xid.New().String()
	}
	if cfg.Provider == "" {
		cfg.Provider = models.WalletProviderNative
	}
	c := &Chain{
		Backend: b, Client: &autoMine{Client: b.Client(), b: b}, Key: key, Addr: addr, Env: cfg.Env,
		Net:     &wallets.Network{ID: cfg.NetworkID, Name: "Sim", ChainID: 1337, NativeSymbol: "ETH", Explorer: "https://sim.example"},
		Manager: wallets.For(cfg.Env), Provider: cfg.Provider,
	}
	c.Manager.UseChain(c.Net, c.Client)
	return c
}

// autoMine mines a block after every broadcast, so receipts are available
// at once.
type autoMine struct {
	simulated.Client
	b *simulated.Backend
}

func (c *autoMine) SendTransaction(ctx context.Context, tx *types.Transaction) error {
	if err := c.Client.SendTransaction(ctx, tx); err != nil {
		return err
	}
	c.b.Commit()
	return nil
}

// Row is the team wallet row of the funded key (a native wallet of TeamID).
func (c *Chain) Row() *models.TeamWallet {
	data, _ := json.Marshal(map[string]string{
		"address": c.Addr.Hex(), "private_key": common.Bytes2Hex(crypto.FromECDSA(c.Key)), "network_id": c.Net.ID,
	})
	addr, network := c.Addr.Hex(), c.Net.ID
	return &models.TeamWallet{ID: "w-" + xid.New().String(), TeamID: TeamID, Name: "sim", WalletProvider: models.WalletProviderNative,
		DefaultNetworkID: &network, EVMWalletAddress: &addr, WalletData: models.Secret(data), CreatedBy: "user1"}
}

// Wallet opens the funded native wallet.
func (c *Chain) Wallet(t testing.TB) wallets.Wallet {
	t.Helper()
	w, err := c.Manager.Open(context.Background(), c.Row())
	if err != nil {
		t.Fatal(err)
	}
	if c.Provider != models.WalletProviderNative {
		return &providerWallet{Wallet: w, provider: c.Provider}
	}
	return w
}

// providerWallet reports another provider name for a native wallet.
type providerWallet struct {
	wallets.Wallet
	provider string
}

func (w *providerWallet) Provider() string { return w.provider }

// Install points onchain.Wallet and onchain.Lookup at the funded wallet for
// the rest of the test. Other addresses are not team wallets, and signing
// requires the own team, as with the real resolvers.
func (c *Chain) Install(t testing.TB) {
	t.Helper()
	w := c.Wallet(t)
	oldWallet, oldLookup := onchain.Wallet, onchain.Lookup
	t.Cleanup(func() { onchain.Wallet, onchain.Lookup = oldWallet, oldLookup })
	notFound := errors.New("wallet is not one of this team's wallets")
	onchain.Wallet = func(ctx context.Context, address string) (wallets.Wallet, error) {
		if !tool.ScopeFrom(ctx).IsOwnTeam {
			return nil, wallets.ErrSigningNotAllowed
		}
		if !strings.EqualFold(strings.TrimSpace(address), c.Addr.Hex()) {
			return nil, notFound
		}
		return w, nil
	}
	onchain.Lookup = func(_ context.Context, address string) (*onchain.ReadWallet, error) {
		if !strings.EqualFold(strings.TrimSpace(address), c.Addr.Hex()) {
			return nil, notFound
		}
		return &onchain.ReadWallet{Address: c.Addr, Provider: c.Provider, Network: c.Net, Client: c.Client}, nil
	}
}

// Context returns an own-team tool context on the chain's environment.
func (c *Chain) Context() context.Context { return tooltest.Context(c.Env) }

// GuestContext returns a tool context of a guest conversation.
func (c *Chain) GuestContext() context.Context {
	ctx := tooltest.Context(c.Env)
	s := *tool.ScopeFrom(ctx)
	s.IsOwnTeam = false
	return tool.WithScope(ctx, &s)
}

// Transact sends a contract call from the funded key and fails the test
// unless it succeeds.
func (c *Chain) Transact(t testing.TB, contract common.Address, a abi.ABI, value *big.Int, method string, args ...any) {
	t.Helper()
	if _, err := onchain.Transact(context.Background(), c.Wallet(t), contract, a, value, method, args...); err != nil {
		t.Fatal(err)
	}
}

// Call runs a view call and fails the test on error.
func (c *Chain) Call(t testing.TB, contract common.Address, a abi.ABI, method string, args ...any) []any {
	t.Helper()
	out, err := wallets.Call(context.Background(), c.Client, contract, a, method, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Balance returns an address's native balance.
func (c *Chain) Balance(t testing.TB, a common.Address) *big.Int {
	t.Helper()
	b, err := c.Client.BalanceAt(context.Background(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TokenBalance returns an address's ERC-20 balance.
func (c *Chain) TokenBalance(t testing.TB, token, owner common.Address) *big.Int {
	t.Helper()
	b, err := wallets.ERC20Balance(context.Background(), c.Client, token, owner)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Code returns a genesis account holding contract code.
func Code(code []byte) types.Account { return types.Account{Code: code} }
