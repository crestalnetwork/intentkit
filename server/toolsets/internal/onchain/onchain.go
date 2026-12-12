// Package onchain holds what the wallet toolsets (erc20, erc721, weth,
// basename, cdp, superfluid, x402) share: team wallet resolution, sending a
// transaction and waiting for it, amount parsing, the well-known token table
// and ERC-20 token details.
package onchain

import (
	"context"
	"errors"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// Wallet resolves one of the scope's team wallets for signing; it fails
// unless the agent's own team runs the conversation. A variable so tests
// can run tools on a simulated chain without a database.
var Wallet = func(ctx context.Context, address string) (wallets.Wallet, error) {
	return wallets.ForScope(ctx, tool.ScopeFrom(ctx), address)
}

// ReadWallet is a team wallet resolved for reads.
type ReadWallet struct {
	// Address is the wallet address (the Safe for safe wallets).
	Address  common.Address
	Provider string
	Network  *wallets.Network
	// Client is the shared RPC client of the wallet's network.
	Client wallets.Client
}

// Lookup resolves one of the scope's team wallets for reads. It works for
// every provider, readonly included, and needs no signing right. A variable
// for tests, like Wallet.
var Lookup = func(ctx context.Context, address string) (*ReadWallet, error) {
	s := tool.ScopeFrom(ctx)
	row, err := wallets.Lookup(ctx, s, address)
	if err != nil {
		return nil, err
	}
	c, n, err := wallets.For(s.Env).Client(ctx, row.Network())
	if err != nil {
		return nil, err
	}
	return &ReadWallet{Address: common.HexToAddress(row.Address()), Provider: row.WalletProvider, Network: n, Client: c}, nil
}

// Send sends tx from w and waits until it is mined. The hash is returned
// whenever the transaction was broadcast, also when it reverted (the error
// then wraps wallets.ErrReverted).
func Send(ctx context.Context, w wallets.Wallet, tx wallets.TxRequest) (common.Hash, error) {
	h, err := w.SendTransaction(ctx, tx)
	if err != nil {
		return h, err
	}
	_, err = w.WaitForReceipt(ctx, h)
	return h, err
}

// Transact sends a contract call from w (wallets.Transact) and waits like
// Send.
func Transact(ctx context.Context, w wallets.Wallet, contract common.Address, a abi.ABI, value *big.Int, method string, args ...any) (common.Hash, error) {
	h, err := wallets.Transact(ctx, w, contract, a, value, method, args...)
	if err != nil {
		return h, err
	}
	_, err = w.WaitForReceipt(ctx, h)
	return h, err
}

// TxInfo renders the hash and explorer link of a transaction for the model.
func TxInfo(w wallets.Wallet, h common.Hash) string {
	return "Transaction hash: " + h.Hex() + "\nExplorer: " + w.Network().TxURL(h)
}

// AddressOr parses an optional address argument, defaulting to def when it
// is empty.
func AddressOr(s string, def common.Address) (common.Address, error) {
	if strings.TrimSpace(s) == "" {
		return def, nil
	}
	return wallets.ParseAddress(s)
}

// ParseAmount parses a positive decimal amount ("1.5") into base units.
func ParseAmount(amount string, decimals uint8) (*big.Int, error) {
	v, err := wallets.ParseUnits(amount, decimals)
	if err != nil {
		return nil, err
	}
	if v.Sign() == 0 {
		return nil, errors.New("amount must be greater than zero")
	}
	return v, nil
}
