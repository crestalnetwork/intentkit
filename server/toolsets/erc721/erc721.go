// Package erc721 reads NFT balances and mints and transfers ERC-721 tokens
// from a team wallet.
package erc721

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed erc721.svg
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:        "erc721",
		Title:       "ERC721",
		Description: "ERC721 NFT management actions including balance checking, minting, and transfers",
		Tags:        []string{"Crypto", "NFT"},
		Wallet:      true,
		Icon:        "erc721.svg",
		IconData:    icon,
		Tools:       []*tool.Tool{getBalance, mint, transfer},
	})
}

// erc721ABI holds the calls these tools make. mint(address,uint256) is the
// common drop signature; contracts with another mint signature revert.
var erc721ABI = wallets.MustABI(`[
{"type":"function","name":"balanceOf","stateMutability":"view","inputs":[{"name":"owner","type":"address"}],"outputs":[{"name":"balance","type":"uint256"}]},
{"type":"function","name":"mint","stateMutability":"nonpayable","inputs":[{"name":"to","type":"address"},{"name":"tokenId","type":"uint256"}],"outputs":[]},
{"type":"function","name":"transferFrom","stateMutability":"nonpayable","inputs":[{"name":"from","type":"address"},{"name":"to","type":"address"},{"name":"tokenId","type":"uint256"}],"outputs":[]}
]`)

type balanceInput struct {
	WalletAddress   string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	ContractAddress string `json:"contract_address" description:"ERC721 NFT contract address"`
	Address         string `json:"address,omitempty" description:"Address to check. Defaults to the wallet_address argument."`
}

var getBalance = tool.New(tool.Spec{
	Name:        "erc721_get_balance",
	Title:       "Get NFT Balance",
	Description: "Get the number of NFTs (ERC721) owned by an address for a given contract.",
	Parallel:    true,
}, func(ctx context.Context, in balanceInput) (tool.Result, error) {
	contract, err := wallets.ParseAddress(in.ContractAddress)
	if err != nil {
		return tool.Result{}, err
	}
	rw, err := onchain.Lookup(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	owner, err := onchain.AddressOr(in.Address, rw.Address)
	if err != nil {
		return tool.Result{}, err
	}
	out, err := wallets.Call(ctx, rw.Client, contract, erc721ABI, "balanceOf", owner)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error getting NFT balance for contract %s: %w", contract.Hex(), err)
	}
	return tool.Text(fmt.Sprintf("Balance of NFTs for contract %s at address %s is %s",
		contract.Hex(), owner.Hex(), out[0].(*big.Int))), nil
})

type mintInput struct {
	WalletAddress   string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	ContractAddress string `json:"contract_address" description:"ERC721 NFT contract address"`
	Destination     string `json:"destination" description:"Address to receive the minted NFT"`
}

var mint = tool.New(tool.Spec{
	Name:        "erc721_mint",
	Title:       "Mint NFT",
	Description: "Mint an ERC721 NFT to a destination address. Do not use the contract address as destination. The contract must support mint and wallet must have permission.",
	TeamOnly:    true,
}, func(ctx context.Context, in mintInput) (tool.Result, error) {
	contract, err := wallets.ParseAddress(in.ContractAddress)
	if err != nil {
		return tool.Result{}, err
	}
	dest, err := wallets.ParseAddress(in.Destination)
	if err != nil {
		return tool.Result{}, err
	}
	if dest == contract {
		return tool.Result{}, errors.New("destination address is the same as the contract address. Please provide a valid recipient address")
	}
	w, err := onchain.Wallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	// The second argument is 1, as in the CDP AgentKit action: a quantity
	// for drop contracts.
	h, err := onchain.Transact(ctx, w, contract, erc721ABI, nil, "mint", dest, big.NewInt(1))
	if errors.Is(err, wallets.ErrReverted) {
		return tool.Result{}, fmt.Errorf("transaction failed (%w). The contract may not support this mint function "+
			"or the wallet may not have permission to mint", err)
	}
	if err != nil {
		return tool.Result{}, fmt.Errorf("error minting NFT %s to %s: %w", contract.Hex(), dest.Hex(), err)
	}
	return tool.Text(fmt.Sprintf("Successfully minted NFT from contract %s to %s\n%s",
		contract.Hex(), dest.Hex(), onchain.TxInfo(w, h))), nil
})

type transferInput struct {
	WalletAddress   string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	ContractAddress string `json:"contract_address" description:"NFT contract address"`
	TokenID         string `json:"token_id" description:"Token ID of the NFT"`
	Destination     string `json:"destination" description:"Recipient address"`
	FromAddress     string `json:"from_address,omitempty" description:"Sender address. Defaults to the wallet_address argument."`
}

var transfer = tool.New(tool.Spec{
	Name:        "erc721_transfer",
	Title:       "Transfer NFT",
	Description: "Transfer an ERC721 NFT to another address. Wallet must own or have approval for the NFT. Ensure sufficient gas.",
	TeamOnly:    true,
}, func(ctx context.Context, in transferInput) (tool.Result, error) {
	contract, err := wallets.ParseAddress(in.ContractAddress)
	if err != nil {
		return tool.Result{}, err
	}
	dest, err := wallets.ParseAddress(in.Destination)
	if err != nil {
		return tool.Result{}, err
	}
	tokenID, ok := new(big.Int).SetString(strings.TrimSpace(in.TokenID), 10)
	if !ok || tokenID.Sign() < 0 {
		return tool.Result{}, fmt.Errorf("invalid token_id %q: expected a non-negative integer", in.TokenID)
	}
	w, err := onchain.Wallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	from, err := onchain.AddressOr(in.FromAddress, w.Address())
	if err != nil {
		return tool.Result{}, err
	}
	h, err := onchain.Transact(ctx, w, contract, erc721ABI, nil, "transferFrom", from, dest, tokenID)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error transferring NFT %s with tokenId %s to %s: %w", contract.Hex(), tokenID, dest.Hex(), err)
	}
	return tool.Text(fmt.Sprintf("Successfully transferred NFT %s with tokenId %s to %s\n%s",
		contract.Hex(), tokenID, dest.Hex(), onchain.TxInfo(w, h))), nil
})
