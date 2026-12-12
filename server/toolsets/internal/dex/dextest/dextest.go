// Package dextest runs the dex toolsets against mock DEX contracts on a
// chaintest chain. The mocks (contracts/Mocks.sol) implement the real
// contracts' ABIs with toy economics; mocks.json holds their compiled ABI
// and bytecode.
package dextest

//go:generate sh gen.sh

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	_ "embed"
	"encoding/json"
	"math/big"
	"strings"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/dex"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed mocks.json
var mocksJSON []byte

type artifact struct {
	abi      abi.ABI
	bytecode []byte
}

var artifacts = func() map[string]artifact {
	var raw map[string]struct {
		ABI      json.RawMessage `json:"abi"`
		Bytecode string          `json:"bytecode"`
	}
	if err := json.Unmarshal(mocksJSON, &raw); err != nil {
		panic(err)
	}
	out := make(map[string]artifact, len(raw))
	for name, a := range raw {
		out[name] = artifact{abi: wallets.MustABI(string(a.ABI)), bytecode: common.FromHex(a.Bytecode)}
	}
	return out
}()

// ABI returns a mock contract's ABI (MockToken, MockDex,
// MockPositionManager, MockMasterChef, MockGauge).
func ABI(contract string) abi.ABI { return artifacts[contract].abi }

// Chain is a chaintest chain with a funded deployer for the mocks. The
// chain's wallet is the team wallet the tools use.
type Chain struct {
	*chaintest.Chain
	t        testing.TB
	deployer *ecdsa.PrivateKey
}

// New starts a chain bound to env (tooltest.Env when nil).
func New(t testing.TB, env *tool.Env) *Chain {
	t.Helper()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	c := chaintest.New(t, chaintest.Config{Env: env,
		Alloc: types.GenesisAlloc{crypto.PubkeyToAddress(key.PublicKey): {Balance: chaintest.Funds}}})
	return &Chain{Chain: c, t: t, deployer: key}
}

// send signs and mines a deployer transaction and requires it to succeed.
func (c *Chain) send(to *common.Address, data []byte) *types.Receipt {
	c.t.Helper()
	ctx := context.Background()
	nonce, err := c.Client.PendingNonceAt(ctx, crypto.PubkeyToAddress(c.deployer.PublicKey))
	require.NoError(c.t, err)
	price, err := c.Client.SuggestGasPrice(ctx)
	require.NoError(c.t, err)
	tx, err := types.SignTx(types.NewTx(&types.LegacyTx{Nonce: nonce, To: to, Gas: 8_000_000, GasPrice: price, Data: data}),
		types.LatestSignerForChainID(big.NewInt(c.Net.ChainID)), c.deployer)
	require.NoError(c.t, err)
	require.NoError(c.t, c.Client.SendTransaction(ctx, tx))
	r, err := c.Client.TransactionReceipt(ctx, tx.Hash())
	require.NoError(c.t, err)
	require.Equal(c.t, types.ReceiptStatusSuccessful, r.Status, "deployer transaction reverted")
	return r
}

// Deploy deploys a mock contract.
func (c *Chain) Deploy(contract string, args ...any) common.Address {
	c.t.Helper()
	a, ok := artifacts[contract]
	require.True(c.t, ok, contract)
	input, err := a.abi.Pack("", args...)
	require.NoError(c.t, err)
	return c.send(nil, append(bytes.Clone(a.bytecode), input...)).ContractAddress
}

// Exec calls a mock contract method from the deployer.
func (c *Chain) Exec(contract string, at common.Address, method string, args ...any) {
	c.t.Helper()
	data, err := artifacts[contract].abi.Pack(method, args...)
	require.NoError(c.t, err)
	c.send(&at, data)
}

// Token deploys a mock ERC-20; a strict token refuses to change a non-zero
// allowance, like USDT.
func (c *Chain) Token(symbol string, decimals uint8, strict bool) common.Address {
	return c.Deploy("MockToken", symbol+" Token", symbol, decimals, strict)
}

// Mint mints tokens to the wallet.
func (c *Chain) Mint(token common.Address, amount *big.Int) {
	c.Exec("MockToken", token, "mint", c.Addr, amount)
}

// Dex deploys WETH, MockDex (quoter, router, factory and voter) and
// MockPositionManager, and registers them as p's deployment on the chain's
// network for the rest of the test.
func (c *Chain) Dex(p *dex.Protocol) *dex.Deployment {
	weth := c.Token("WETH", 18, false)
	m := c.Deploy("MockDex", weth)
	d := &dex.Deployment{Quoter: m, Router: m, Factory: m, PositionManager: c.Deploy("MockPositionManager"),
		Wrapped: weth, WrappedSymbol: "WETH"}
	p.Deployments[c.Net.ID] = d
	c.t.Cleanup(func() { delete(p.Deployments, c.Net.ID) })
	return d
}

// SetRate makes pools of a key quote rate (output per 1e18 input); zero
// removes them.
func (c *Chain) SetRate(d *dex.Deployment, key int64, rate *big.Int) {
	c.Exec("MockDex", d.Quoter, "setRate", big.NewInt(key), rate)
}

// SetPool registers a pool for a pair in the factory.
func (c *Chain) SetPool(d *dex.Deployment, a, b common.Address, key int64, pool common.Address) {
	c.Exec("MockDex", d.Factory, "setPool", a, b, big.NewInt(key), pool)
}

// Ordered returns the symbols of tokens a and b in pool order.
func Ordered(a, b common.Address, symA, symB string) (string, string) {
	if strings.ToLower(a.Hex()) < strings.ToLower(b.Hex()) {
		return symA, symB
	}
	return symB, symA
}

// Ether is n * 1e18.
func Ether(n int64) *big.Int { return Units(n, 18) }

// Units is n * 10^decimals.
func Units(n int64, decimals uint8) *big.Int {
	return new(big.Int).Mul(big.NewInt(n), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil))
}

// Ptr returns a pointer to v.
func Ptr[T any](v T) *T { return &v }

// MemStore is an in-memory dex.Store.
type MemStore struct {
	mu sync.Mutex
	m  map[string][]byte
}

var _ dex.Store = (*MemStore)(nil)

func memKey(toolName, key string) string { return toolName + "\x00" + key }

// Get implements dex.Store.
func (s *MemStore) Get(_ context.Context, toolName, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.m[memKey(toolName, key)]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, out)
}

// Save implements dex.Store.
func (s *MemStore) Save(_ context.Context, toolName, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string][]byte{}
	}
	s.m[memKey(toolName, key)] = b
	return nil
}

// Delete implements dex.Store.
func (s *MemStore) Delete(_ context.Context, toolName, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, memKey(toolName, key))
	return nil
}

// Raw returns the stored JSON of (tool, key), "" when absent.
func (s *MemStore) Raw(toolName, key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.m[memKey(toolName, key)])
}
