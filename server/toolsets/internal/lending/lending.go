// Package lending holds what the EVM lending toolsets (aave_v3, morpho)
// share on top of package onchain: tool builders with an error prefix,
// process-wide token metadata and the approve-then-call flow.
package lending

import (
	"context"
	"fmt"
	"math/big"
	"strings"
	"sync"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// TextTool builds a tool returning text; errors are prefixed with failure.
func TextTool[In any](spec tool.Spec, failure string, run func(ctx context.Context, in In) (string, error)) *tool.Tool {
	return tool.New(spec, func(ctx context.Context, in In) (tool.Result, error) {
		text, err := run(ctx, in)
		if err != nil {
			return tool.Result{}, fmt.Errorf("%s: %w", failure, err)
		}
		return tool.Text(text), nil
	})
}

// WalletInput is a tool input naming a team wallet (wallet_address).
type WalletInput interface {
	Wallet() string
}

// SigningTool builds a team-only TextTool that runs with the signing
// wallet its input names; guests and other teams' wallets are refused.
func SigningTool[In WalletInput](spec tool.Spec, failure string,
	run func(ctx context.Context, w wallets.Wallet, in In) (string, error)) *tool.Tool {
	spec.TeamOnly = true
	return TextTool(spec, failure, func(ctx context.Context, in In) (string, error) {
		w, err := onchain.Wallet(ctx, in.Wallet())
		if err != nil {
			return "", err
		}
		return run(ctx, w, in)
	})
}

// ReadTool builds a parallel TextTool that reads on the network of the
// team wallet its input names; no signing right is needed.
func ReadTool[In WalletInput](spec tool.Spec, failure string,
	run func(ctx context.Context, c wallets.Client, n *wallets.Network, in In) (string, error)) *tool.Tool {
	spec.Parallel = true
	return TextTool(spec, failure, func(ctx context.Context, in In) (string, error) {
		w, err := onchain.Lookup(ctx, in.Wallet())
		if err != nil {
			return "", err
		}
		return run(ctx, w.Client, w.Network, in)
	})
}

// NetworkClient returns the shared RPC client of a network for tools that
// read without a wallet.
func NetworkClient(ctx context.Context, networkID string) (wallets.Client, *wallets.Network, error) {
	return wallets.For(tool.ScopeFrom(ctx).Env).Client(ctx, networkID)
}

// Token is the display metadata of an ERC-20 token.
type Token struct {
	Decimals uint8
	Symbol   string
}

type tokenKey struct {
	chainID int64
	addr    common.Address
}

// maxCachedTokens bounds the token cache; it is cleared when full.
const maxCachedTokens = 10_000

// tokens caches token metadata for the process: decimals never change and
// symbols practically never, so one lookup serves every agent.
var (
	tokensMu sync.RWMutex
	tokens   = map[tokenKey]Token{}
)

// TokenInfo returns a token's decimals and symbol, reading the chain once
// per process. A token whose symbol cannot be read is shown by its
// shortened address and looked up again next time.
func TokenInfo(ctx context.Context, c ethereum.ContractCaller, chainID int64, token common.Address) (Token, error) {
	key := tokenKey{chainID, token}
	tokensMu.RLock()
	t, ok := tokens[key]
	tokensMu.RUnlock()
	if ok {
		return t, nil
	}
	var (
		wg     sync.WaitGroup
		symbol string
		symErr error
	)
	wg.Go(func() { symbol, symErr = wallets.ERC20Symbol(ctx, c, token) })
	decimals, err := wallets.ERC20Decimals(ctx, c, token)
	wg.Wait()
	if err != nil {
		return Token{}, fmt.Errorf("token %s: %w", token.Hex(), err)
	}
	if symErr != nil || symbol == "" {
		return Token{Decimals: decimals, Symbol: token.Hex()[:10] + "..."}, nil
	}
	t = Token{Decimals: decimals, Symbol: symbol}
	tokensMu.Lock()
	if len(tokens) >= maxCachedTokens {
		clear(tokens)
	}
	tokens[key] = t
	tokensMu.Unlock()
	return t, nil
}

// IsMax reports whether an amount argument asks for the whole position.
func IsMax(amount string) bool {
	return strings.EqualFold(strings.TrimSpace(amount), "max")
}

// Exec sends a contract call from the wallet and waits until it is mined;
// errors name the method, so a failed approval reads as one.
func Exec(ctx context.Context, w wallets.Wallet, contract common.Address, a abi.ABI, method string, args ...any) (common.Hash, error) {
	h, err := onchain.Transact(ctx, w, contract, a, nil, method, args...)
	if err != nil {
		return h, fmt.Errorf("%s: %w", method, err)
	}
	return h, nil
}

// EnsureAllowance approves spender for amount when the wallet's allowance
// is lower, waiting for each approval to be mined. A non-zero allowance is
// reset to zero first: tokens such as USDT revert when one non-zero
// allowance replaces another.
func EnsureAllowance(ctx context.Context, w wallets.Wallet, token, spender common.Address, amount *big.Int) error {
	_, err := wallets.EnsureAllowance(ctx, w, token, spender, amount)
	return err
}
