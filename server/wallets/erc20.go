package wallets

import (
	"bytes"
	"context"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// MustABI parses a JSON ABI; use it for package-level ABI values.
func MustABI(def string) abi.ABI {
	a, err := abi.JSON(strings.NewReader(def))
	if err != nil {
		panic(fmt.Sprintf("wallets: invalid ABI: %v", err))
	}
	return a
}

// Call runs a read-only contract call at the latest block and unpacks its
// outputs.
func Call(ctx context.Context, c ethereum.ContractCaller, contract common.Address, a abi.ABI, method string, args ...any) ([]any, error) {
	data, err := a.Pack(method, args...)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", method, err)
	}
	out, err := c.CallContract(ctx, ethereum.CallMsg{To: &contract, Data: data}, nil)
	if err != nil {
		return nil, fmt.Errorf("call %s: %w", method, err)
	}
	res, err := a.Unpack(method, out)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", method, err)
	}
	return res, nil
}

// Transact sends a contract call from the wallet.
func Transact(ctx context.Context, w Wallet, contract common.Address, a abi.ABI, value *big.Int, method string, args ...any) (common.Hash, error) {
	data, err := a.Pack(method, args...)
	if err != nil {
		return common.Hash{}, fmt.Errorf("encode %s: %w", method, err)
	}
	return w.SendTransaction(ctx, TxRequest{To: contract, Value: value, Data: data})
}

// ERC20ABI is the standard ERC-20 interface.
var ERC20ABI = MustABI(`[
{"type":"function","name":"name","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"string"}]},
{"type":"function","name":"symbol","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"string"}]},
{"type":"function","name":"decimals","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"uint8"}]},
{"type":"function","name":"totalSupply","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"balanceOf","stateMutability":"view","inputs":[{"name":"account","type":"address"}],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"allowance","stateMutability":"view","inputs":[{"name":"owner","type":"address"},{"name":"spender","type":"address"}],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"approve","inputs":[{"name":"spender","type":"address"},{"name":"amount","type":"uint256"}],"outputs":[{"name":"","type":"bool"}]},
{"type":"function","name":"transfer","inputs":[{"name":"to","type":"address"},{"name":"amount","type":"uint256"}],"outputs":[{"name":"","type":"bool"}]},
{"type":"function","name":"transferFrom","inputs":[{"name":"from","type":"address"},{"name":"to","type":"address"},{"name":"amount","type":"uint256"}],"outputs":[{"name":"","type":"bool"}]}
]`)

func callBig(ctx context.Context, c ethereum.ContractCaller, token common.Address, method string, args ...any) (*big.Int, error) {
	out, err := Call(ctx, c, token, ERC20ABI, method, args...)
	if err != nil {
		return nil, err
	}
	return out[0].(*big.Int), nil
}

// ERC20Balance returns owner's token balance in base units.
func ERC20Balance(ctx context.Context, c ethereum.ContractCaller, token, owner common.Address) (*big.Int, error) {
	return callBig(ctx, c, token, "balanceOf", owner)
}

// ERC20Allowance returns what spender may move from owner.
func ERC20Allowance(ctx context.Context, c ethereum.ContractCaller, token, owner, spender common.Address) (*big.Int, error) {
	return callBig(ctx, c, token, "allowance", owner, spender)
}

// ERC20Decimals returns the token's decimals.
func ERC20Decimals(ctx context.Context, c ethereum.ContractCaller, token common.Address) (uint8, error) {
	out, err := Call(ctx, c, token, ERC20ABI, "decimals")
	if err != nil {
		return 0, err
	}
	return out[0].(uint8), nil
}

// ERC20Symbol returns the token's symbol, also for tokens that return it
// as bytes32.
func ERC20Symbol(ctx context.Context, c ethereum.ContractCaller, token common.Address) (string, error) {
	data, _ := ERC20ABI.Pack("symbol")
	out, err := c.CallContract(ctx, ethereum.CallMsg{To: &token, Data: data}, nil)
	if err != nil {
		return "", fmt.Errorf("call symbol: %w", err)
	}
	if res, err := ERC20ABI.Unpack("symbol", out); err == nil {
		return res[0].(string), nil
	}
	if len(out) == 32 {
		return string(bytes.TrimRight(out, "\x00")), nil
	}
	return "", fmt.Errorf("decode symbol: unexpected %d-byte result", len(out))
}

// NativeBalance returns the wallet's gas token balance in wei.
func NativeBalance(ctx context.Context, w Wallet) (*big.Int, error) {
	return w.Client().BalanceAt(ctx, w.Address(), nil)
}

func erc20TransferData(to common.Address, amount *big.Int) []byte {
	return mustPack(ERC20ABI, "transfer", to, amount)
}

// ERC20Transfer sends tokens from the wallet. Safe wallets apply their
// spending limit to it.
func ERC20Transfer(ctx context.Context, w Wallet, token, to common.Address, amount *big.Int) (common.Hash, error) {
	return w.SendTransaction(ctx, TxRequest{To: token, Data: erc20TransferData(to, amount)})
}

// ERC20Approve approves spender for amount.
func ERC20Approve(ctx context.Context, w Wallet, token, spender common.Address, amount *big.Int) (common.Hash, error) {
	return Transact(ctx, w, token, ERC20ABI, nil, "approve", spender, amount)
}

// EnsureAllowance approves spender for amount when its allowance is lower,
// and waits for the approval to be mined (resetting a non-zero allowance to
// zero first, as USDT requires). It returns the approval receipt,
// or nil when the allowance already sufficed.
func EnsureAllowance(ctx context.Context, w Wallet, token, spender common.Address, amount *big.Int) (*types.Receipt, error) {
	cur, err := ERC20Allowance(ctx, w.Client(), token, w.Address(), spender)
	if err != nil {
		return nil, err
	}
	if cur.Cmp(amount) >= 0 {
		return nil, nil
	}
	// USDT-style tokens revert when changing a non-zero allowance to
	// another non-zero value, so reset it first.
	if cur.Sign() > 0 {
		h, err := ERC20Approve(ctx, w, token, spender, new(big.Int))
		if err != nil {
			return nil, err
		}
		if _, err := w.WaitForReceipt(ctx, h); err != nil {
			return nil, err
		}
	}
	h, err := ERC20Approve(ctx, w, token, spender, amount)
	if err != nil {
		return nil, err
	}
	return w.WaitForReceipt(ctx, h)
}
