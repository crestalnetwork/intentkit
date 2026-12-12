// Package weth wraps native ETH into WETH and unwraps it from a team
// wallet.
package weth

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed weth.svg
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:        "weth",
		Title:       "WETH",
		Description: "Wrap and unwrap ETH to/from WETH (Wrapped ETH)",
		Tags:        []string{"Crypto", "DeFi"},
		Wallet:      true,
		Icon:        "weth.svg",
		IconData:    icon,
		Tools:       []*tool.Tool{wrapEth, unwrapEth},
	})
}

var wethABI = wallets.MustABI(`[
{"type":"function","name":"deposit","stateMutability":"payable","inputs":[],"outputs":[]},
{"type":"function","name":"withdraw","stateMutability":"nonpayable","inputs":[{"name":"wad","type":"uint256"}],"outputs":[]}
]`)

// wethOf returns the WETH token of the wallet's network.
func wethOf(w wallets.Wallet) (common.Address, error) {
	addr, ok := onchain.TokenAddress(w.Network().ID, "WETH")
	if !ok {
		return common.Address{}, fmt.Errorf("WETH not supported on network %s", w.Network().ID)
	}
	return addr, nil
}

type wrapInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	AmountToWrap  string `json:"amount_to_wrap" description:"Amount of ETH to wrap (e.g. '0.1')"`
}

var wrapEth = tool.New(tool.Spec{
	Name:        "weth_wrap_eth",
	Title:       "Wrap ETH",
	Description: "Wrap ETH to WETH (1:1 conversion). Ensure sufficient ETH for the amount plus gas fees.",
	TeamOnly:    true,
}, func(ctx context.Context, in wrapInput) (tool.Result, error) {
	amount, err := onchain.ParseAmount(in.AmountToWrap, 18)
	if err != nil {
		return tool.Result{}, err
	}
	w, err := onchain.Wallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	token, err := wethOf(w)
	if err != nil {
		return tool.Result{}, err
	}
	bal, err := wallets.NativeBalance(ctx, w)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error wrapping ETH: %w", err)
	}
	if bal.Cmp(amount) < 0 {
		return tool.Result{}, fmt.Errorf("insufficient ETH balance. Requested to wrap %s ETH, but only %s ETH is available. "+
			"Note: You also need additional ETH for gas fees", strings.TrimSpace(in.AmountToWrap), wallets.FormatUnits(bal, 18))
	}
	h, err := onchain.Transact(ctx, w, token, wethABI, amount, "deposit")
	if err != nil {
		return tool.Result{}, fmt.Errorf("error wrapping ETH: %w", err)
	}
	return tool.Text(fmt.Sprintf("Wrapped %s ETH to WETH.\n%s", strings.TrimSpace(in.AmountToWrap), onchain.TxInfo(w, h))), nil
})

type unwrapInput struct {
	WalletAddress  string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	AmountToUnwrap string `json:"amount_to_unwrap" description:"Amount of WETH to unwrap (e.g. '0.1')"`
}

var unwrapEth = tool.New(tool.Spec{
	Name:        "weth_unwrap_eth",
	Title:       "Unwrap WETH",
	Description: "Unwrap WETH to native ETH (1:1 conversion). Ensure sufficient WETH balance and ETH for gas.",
	TeamOnly:    true,
}, func(ctx context.Context, in unwrapInput) (tool.Result, error) {
	amount, err := onchain.ParseAmount(in.AmountToUnwrap, 18)
	if err != nil {
		return tool.Result{}, err
	}
	w, err := onchain.Wallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	token, err := wethOf(w)
	if err != nil {
		return tool.Result{}, err
	}
	bal, err := wallets.ERC20Balance(ctx, w.Client(), token, w.Address())
	if err != nil {
		return tool.Result{}, fmt.Errorf("error unwrapping WETH: %w", err)
	}
	if bal.Cmp(amount) < 0 {
		return tool.Result{}, fmt.Errorf("insufficient WETH balance. Requested to unwrap %s WETH, but only %s WETH is available",
			strings.TrimSpace(in.AmountToUnwrap), wallets.FormatUnits(bal, 18))
	}
	h, err := onchain.Transact(ctx, w, token, wethABI, nil, "withdraw", amount)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error unwrapping WETH: %w", err)
	}
	return tool.Text(fmt.Sprintf("Unwrapped %s WETH to ETH.\n%s", strings.TrimSpace(in.AmountToUnwrap), onchain.TxInfo(w, h))), nil
})
