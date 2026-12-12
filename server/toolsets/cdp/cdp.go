// Package cdp reads the balance and details of Coinbase Developer Platform
// team wallets and sends their native token.
package cdp

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed cdp.png
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:        "cdp",
		Title:       "Wallet Operations",
		Description: "Basic wallet operations including balance checking, wallet details, and native token transfers. Works with any EVM-compatible wallet.",
		Tags:        []string{"Crypto", "DeFi"},
		Wallet:      true,
		Icon:        "cdp.png",
		IconData:    icon,
		Tools:       []*tool.Tool{getBalance, getWalletDetails, nativeTransfer},
	})
}

// errNotCDP rejects wallets of other providers: these tools are bound to
// CDP wallets on purpose.
var errNotCDP = errors.New("this tool is only available when the wallet provider is 'cdp'")

// readCDP resolves a CDP team wallet for reads and returns its native
// balance in wei.
func readCDP(ctx context.Context, address string) (*onchain.ReadWallet, *big.Int, error) {
	rw, err := onchain.Lookup(ctx, address)
	if err != nil {
		return nil, nil, err
	}
	if rw.Provider != models.WalletProviderCDP {
		return nil, nil, errNotCDP
	}
	bal, err := rw.Client.BalanceAt(ctx, rw.Address, nil)
	if err != nil {
		return nil, nil, err
	}
	return rw, bal, nil
}

type walletInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
}

var getBalance = tool.New(tool.Spec{
	Name:        "cdp_get_balance",
	Title:       "Get Balance",
	Description: "Get the native token balance (ETH, MATIC, etc.).",
	Parallel:    true,
}, func(ctx context.Context, in walletInput) (tool.Result, error) {
	rw, bal, err := readCDP(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error getting balance: %w", err)
	}
	return tool.Text(fmt.Sprintf("Native balance at address %s:\n- %s wei\n- %s %s",
		rw.Address.Hex(), bal, wallets.FormatUnits(bal, 18), rw.Network.NativeSymbol)), nil
})

var getWalletDetails = tool.New(tool.Spec{
	Name:        "cdp_get_wallet_details",
	Title:       "Get Wallet Details",
	Description: "Get wallet details including address, network, balance, and provider type.",
	Parallel:    true,
}, func(ctx context.Context, in walletInput) (tool.Result, error) {
	rw, bal, err := readCDP(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error getting wallet details: %w", err)
	}
	n := rw.Network
	return tool.Text(fmt.Sprintf(`Wallet Details:
- Provider: CDP (Coinbase Developer Platform)
- Address: %s
- Network:
  * Name: %s
  * Network ID: %s
  * Chain ID: %d
- Native Balance: %s wei
- Native Balance: %s %s`, rw.Address.Hex(), n.Name, n.ID, n.ChainID, bal, wallets.FormatUnits(bal, 18), n.NativeSymbol)), nil
})

type transferInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	To            string `json:"to" description:"Destination address"`
	Value         string `json:"value" description:"Amount in whole units (e.g. '0.1' for 0.1 ETH)"`
}

var nativeTransfer = tool.New(tool.Spec{
	Name:        "cdp_native_transfer",
	Title:       "Native Transfer",
	Description: "Transfer native tokens (ETH, MATIC, etc.) to another address. Ensure sufficient balance for transfer and gas.",
	TeamOnly:    true,
}, func(ctx context.Context, in transferInput) (tool.Result, error) {
	to, err := wallets.ParseAddress(in.To)
	if err != nil {
		return tool.Result{}, err
	}
	value, err := onchain.ParseAmount(in.Value, 18)
	if err != nil {
		return tool.Result{}, err
	}
	w, err := onchain.Wallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	if w.Provider() != models.WalletProviderCDP {
		return tool.Result{}, errNotCDP
	}
	bal, err := wallets.NativeBalance(ctx, w)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error during transfer: %w", err)
	}
	if bal.Cmp(value) < 0 {
		return tool.Result{}, fmt.Errorf("insufficient balance. Requested to send %s, but only %s is available. "+
			"Note: You also need additional funds for gas fees", strings.TrimSpace(in.Value), wallets.FormatUnits(bal, 18))
	}
	h, err := onchain.Send(ctx, w, wallets.TxRequest{To: to, Value: value})
	if err != nil {
		return tool.Result{}, fmt.Errorf("error during transfer: %w", err)
	}
	return tool.Text(fmt.Sprintf("Transferred %s %s to %s\n%s",
		strings.TrimSpace(in.Value), w.Network().NativeSymbol, to.Hex(), onchain.TxInfo(w, h))), nil
})
