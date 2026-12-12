// Package erc20 reads ERC-20 balances, looks up well-known token addresses
// and transfers tokens from a team wallet.
package erc20

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed erc20.svg
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:        "erc20",
		Title:       "ERC20",
		Description: "ERC20 token balance, transfer, and lookup actions",
		Tags:        []string{"Crypto", "DeFi"},
		Wallet:      true,
		Icon:        "erc20.svg",
		IconData:    icon,
		Tools:       []*tool.Tool{getBalance, transfer, getTokenAddress},
	})
}

type balanceInput struct {
	WalletAddress   string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	ContractAddress string `json:"contract_address" description:"ERC20 token contract address"`
	Address         string `json:"address,omitempty" description:"Address to check balance for. Defaults to the wallet_address argument."`
}

var getBalance = tool.New(tool.Spec{
	Name:        "erc20_get_balance",
	Title:       "Get ERC20 Balance",
	Description: "Get an ERC20 token balance. Use erc20_get_token_address first if only a symbol is provided.",
	Parallel:    true,
}, func(ctx context.Context, in balanceInput) (tool.Result, error) {
	token, err := wallets.ParseAddress(in.ContractAddress)
	if err != nil {
		return tool.Result{}, err
	}
	// Resolving the wallet checks it belongs to the team and picks its
	// network; reads need no signing right.
	rw, err := onchain.Lookup(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	holder, err := onchain.AddressOr(in.Address, rw.Address)
	if err != nil {
		return tool.Result{}, err
	}
	d, err := onchain.GetTokenDetails(ctx, rw.Client, token, holder)
	if err == nil && d == nil {
		err = notToken(token)
	}
	if err != nil {
		return tool.Result{}, fmt.Errorf("error getting balance: %w", err)
	}
	return tool.Text(fmt.Sprintf("Balance of %s (%s) at address %s is %s (contract: %s)",
		d.Name, d.Symbol, holder.Hex(), d.FormattedBalance(), token.Hex())), nil
})

func notToken(token common.Address) error {
	return fmt.Errorf("could not fetch token details for %s. Please verify the token address is correct", token.Hex())
}

type transferInput struct {
	WalletAddress      string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	ContractAddress    string `json:"contract_address" description:"ERC20 token contract address"`
	DestinationAddress string `json:"destination_address" description:"Recipient address"`
	Amount             string `json:"amount" description:"Amount in whole units (e.g. '10.5' for 10.5 USDC)"`
}

var transfer = tool.New(tool.Spec{
	Name:        "erc20_transfer",
	Title:       "Transfer ERC20",
	Description: "Transfer ERC20 tokens to another address. Use erc20_get_token_address first if only a symbol is provided. Ensure sufficient balance for transfer and gas.",
	TeamOnly:    true,
}, func(ctx context.Context, in transferInput) (tool.Result, error) {
	token, err := wallets.ParseAddress(in.ContractAddress)
	if err != nil {
		return tool.Result{}, err
	}
	dest, err := wallets.ParseAddress(in.DestinationAddress)
	if err != nil {
		return tool.Result{}, err
	}
	// Guardrail against loss of funds.
	if dest == token {
		return tool.Result{}, errors.New("transfer destination is the token contract address. Refusing transfer to prevent loss of funds")
	}
	w, err := onchain.Wallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}

	// One request reads the token and checks the destination: a
	// destination that is itself an ERC-20 contract is refused too.
	ds, err := onchain.GetTokensDetails(ctx, w.Client(), w.Address(), token, dest)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error transferring the asset: %w", err)
	}
	d := ds[0]
	if d == nil {
		return tool.Result{}, fmt.Errorf("error transferring the asset: %w", notToken(token))
	}
	if ds[1] != nil {
		return tool.Result{}, errors.New("transfer destination is an ERC20 token contract. Refusing to transfer to prevent loss of funds")
	}

	amount, err := onchain.ParseAmount(in.Amount, d.Decimals)
	if err != nil {
		return tool.Result{}, err
	}
	if d.Balance.Cmp(amount) < 0 {
		return tool.Result{}, fmt.Errorf("insufficient %s (%s) token balance. Requested to send %s of %s, but only %s is available",
			d.Name, token.Hex(), in.Amount, d.Name, d.FormattedBalance())
	}
	// Safe wallets apply their spending limit to token transfers.
	h, err := wallets.ERC20Transfer(ctx, w, token, dest, amount)
	if err == nil {
		_, err = w.WaitForReceipt(ctx, h)
	}
	if err != nil {
		return tool.Result{}, fmt.Errorf("error transferring the asset: %w", err)
	}
	return tool.Text(fmt.Sprintf("Transferred %s of %s (%s) to %s.\n%s",
		strings.TrimSpace(in.Amount), d.Name, token.Hex(), dest.Hex(), onchain.TxInfo(w, h))), nil
})

type tokenAddressInput struct {
	Symbol    string `json:"symbol" description:"Token symbol (e.g. USDC, WETH)"`
	NetworkID string `json:"network_id,omitempty" description:"Network to look up the token on: base-mainnet, base-sepolia, ethereum-mainnet, polygon-mainnet, arbitrum-mainnet or optimism-mainnet. Use the network of the wallet you will operate with."`
}

var getTokenAddress = tool.New(tool.Spec{
	Name:        "erc20_get_token_address",
	Title:       "Get Token Address",
	Description: "Get the contract address for a token symbol on a network. Returns available symbols if not found.",
	Parallel:    true,
}, func(_ context.Context, in tokenAddressInput) (tool.Result, error) {
	network := strings.TrimSpace(in.NetworkID)
	if network == "" {
		network = "base-mainnet"
	}
	symbol := strings.ToUpper(strings.TrimSpace(in.Symbol))
	if addr, ok := onchain.TokenAddress(network, symbol); ok {
		return tool.Text(fmt.Sprintf("Token address for %s on %s: %s", symbol, network, addr.Hex())), nil
	}
	known := onchain.Tokens(network)
	if len(known) == 0 {
		return tool.Result{}, fmt.Errorf("token symbol %q not found. No token symbols are configured for network %s", in.Symbol, network)
	}
	symbols := make([]string, len(known))
	for i, t := range known {
		symbols[i] = t.Symbol
	}
	return tool.Result{}, fmt.Errorf("token symbol %q not found on %s. Available token symbols: %s",
		in.Symbol, network, strings.Join(symbols, ", "))
})
