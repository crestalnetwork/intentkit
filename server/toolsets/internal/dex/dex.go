// Package dex implements the concentrated-liquidity DEX tools shared by the
// uniswap, pancakeswap and aerodrome toolsets: quotes through QuoterV2,
// single-pool swaps, full-range liquidity positions and optional farming.
//
// A Protocol describes one DEX (its deployments, how pools are keyed and
// its farm); the toolset packages declare the tool schemas and call the
// Protocol methods. The engine methods take a wallet or an RPC client, so
// they run against any chain, a simulated one included.
package dex

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// Deployment is a DEX's contracts on one network.
type Deployment struct {
	Quoter, Router, PositionManager, Factory common.Address
	// Wrapped is the wrapped native token that stands in for "native".
	Wrapped       common.Address
	WrappedSymbol string
	// Farm is the farm's entry contract (MasterChef V3, Aerodrome Voter);
	// zero when the network has none.
	Farm common.Address
}

// Pool is a pool key (fee tier or tick spacing) with its tick spacing.
type Pool struct {
	Key, Spacing int64
}

// TickSpacings lists pools keyed by their own tick spacing.
func TickSpacings(spacings ...int64) []Pool {
	pools := make([]Pool, len(spacings))
	for i, s := range spacings {
		pools[i] = Pool{Key: s, Spacing: s}
	}
	return pools
}

// Protocol describes one DEX.
type Protocol struct {
	// Name labels outputs ("Uniswap V3").
	Name string
	// Prefix starts the toolset's tool names ("uniswap").
	Prefix string
	Kind   *PoolKind
	// Pools are the pools of a pair, in the order quotes probe them.
	Pools []Pool
	// Deployments by network id.
	Deployments map[string]*Deployment
	// Unsupported is the error for a network without a deployment.
	Unsupported func(networkID string) error
	// Farm stakes new positions for rewards; nil when the DEX has none.
	Farm Farm
	// StakedTool is the tool-data namespace of the lists of positions
	// staked in Farm.
	StakedTool string
}

// Farm stakes liquidity positions for protocol rewards (PancakeSwap
// MasterChef V3, Aerodrome gauges). The protocol records which positions
// it staked and where; farms only talk to the chain.
type Farm interface {
	// Reward is the symbol of the reward token (18 decimals).
	Reward() string
	// Stake stakes a freshly minted position (tokenID is nil when the mint
	// receipt named none). It returns the contract now holding the position
	// (zero when not staked) and the farming status line.
	Stake(ctx context.Context, w wallets.Wallet, d *Deployment, tokenID *big.Int, pool common.Address) (holder common.Address, status string)
	// Pending returns owner's pending reward on a position it staked at
	// holder (as recorded, zero when unknown); false when it is not staked
	// there.
	Pending(ctx context.Context, c ethereum.ContractCaller, d *Deployment, holder, owner common.Address, tokenID *big.Int) (*big.Int, bool)
	// Withdraw takes a staked position from holder back to the wallet,
	// paying out its reward.
	Withdraw(ctx context.Context, w wallets.Wallet, d *Deployment, holder common.Address, tokenID *big.Int) error
}

// NotSupported returns the Unsupported error of a multi-network DEX.
func NotSupported(brand string, networks ...string) func(string) error {
	list := strings.Join(networks, ", ")
	return func(id string) error {
		return fmt.Errorf("%s not supported on wallet network %s. Supported: %s", brand, id, list)
	}
}

func (p *Protocol) deployment(networkID string) (*Deployment, error) {
	if d, ok := p.Deployments[networkID]; ok {
		return d, nil
	}
	return nil, p.Unsupported(networkID)
}

// tickSpacing returns the tick spacing of a pool key, false when the key is
// not one of the protocol's.
func (p *Protocol) tickSpacing(key int64) (int64, bool) {
	i := slices.IndexFunc(p.Pools, func(pool Pool) bool { return pool.Key == key })
	if i < 0 {
		return 0, false
	}
	return p.Pools[i].Spacing, true
}

func (p *Protocol) invalidKey(key int64) error {
	valid := make([]string, len(p.Pools))
	for i, pool := range p.Pools {
		valid[i] = strconv.FormatInt(pool.Key, 10)
	}
	return fmt.Errorf("invalid %s %d. Valid: %s", p.Kind.name, key, strings.Join(valid, ", "))
}

// Store is per-agent persistent tool data.
type Store interface {
	// Get decodes the value of (tool, key) into out; false when absent.
	Get(ctx context.Context, tool, key string, out any) (bool, error)
	Save(ctx context.Context, tool, key string, v any) error
	Delete(ctx context.Context, tool, key string) error
}

// agentStore is the tool data of a scope's agent.
type agentStore struct {
	db      *gorm.DB
	agentID string
}

func storeOf(ctx context.Context) Store {
	s := tool.ScopeFrom(ctx)
	return agentStore{db: s.Env.DB, agentID: s.Agent.ID}
}

func (a agentStore) Get(ctx context.Context, toolName, key string, out any) (bool, error) {
	return models.GetAgentToolData(ctx, a.db, a.agentID, toolName, key, out)
}

func (a agentStore) Save(ctx context.Context, toolName, key string, v any) error {
	return models.SaveAgentToolData(ctx, a.db, a.agentID, toolName, key, v)
}

func (a agentStore) Delete(ctx context.Context, toolName, key string) error {
	return models.DeleteAgentToolData(ctx, a.db, a.agentID, toolName, key)
}

// Tool glue: resolve what the engine methods need from the call's scope.

// QuoteOn runs Quote on a network named by the caller (no wallet needed).
func (p *Protocol) QuoteOn(ctx context.Context, networkID string, r QuoteRequest) (tool.Result, error) {
	m := wallets.For(tool.ScopeFrom(ctx).Env)
	if n, err := m.Network(networkID); err == nil {
		networkID = n.ID // aliases
	}
	if _, err := p.deployment(networkID); err != nil {
		return tool.Result{}, err
	}
	c, n, err := m.Client(ctx, networkID)
	if err != nil {
		return tool.Result{}, err
	}
	return text(p.Quote(ctx, c, n, r))
}

// PositionsOf runs Positions for one of the team's wallets; it needs no
// signing right, so it also serves readonly wallets and guests.
func (p *Protocol) PositionsOf(ctx context.Context, walletAddress string) (tool.Result, error) {
	rw, err := onchain.Lookup(ctx, walletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	if rw.Address == (common.Address{}) {
		return tool.Result{}, errors.New("this wallet has no EVM address")
	}
	return text(p.Positions(ctx, rw.Client, rw.Network, rw.Address, storeOf(ctx)))
}

// WithWallet resolves a team wallet for signing and runs fn with it and the
// agent's tool data.
func WithWallet(ctx context.Context, walletAddress string, fn func(w wallets.Wallet, st Store) (string, error)) (tool.Result, error) {
	w, err := onchain.Wallet(ctx, walletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	return text(fn(w, storeOf(ctx)))
}

func text(s string, err error) (tool.Result, error) {
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Text(s), nil
}

// Or dereferences an optional tool argument, def when absent.
func Or[T any](v *T, def T) T {
	if v == nil {
		return def
	}
	return *v
}
