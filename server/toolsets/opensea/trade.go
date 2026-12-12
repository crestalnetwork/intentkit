package opensea

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// listingArgs are the validated arguments of a new listing.
type listingArgs struct {
	nft     common.Address
	tokenID *big.Int
	price   *big.Int
	hours   int
}

func parseListing(contract, tokenID, price string, hours int) (listingArgs, error) {
	nft, err := wallets.ParseAddress(contract)
	if err != nil {
		return listingArgs{}, err
	}
	id, ok := new(big.Int).SetString(strings.TrimSpace(tokenID), 10)
	if !ok || id.Sign() < 0 {
		return listingArgs{}, fmt.Errorf("invalid token_id %q", tokenID)
	}
	wei, err := onchain.ParseAmount(price, 18)
	if err != nil {
		return listingArgs{}, err
	}
	if hours == 0 {
		hours = defaultExpirationHours
	}
	if hours < 1 || hours > maxExpirationHours {
		return listingArgs{}, fmt.Errorf("expiration_hours must be between 1 and %d", maxExpirationHours)
	}
	return listingArgs{nft: nft, tokenID: id, price: wei, hours: hours}, nil
}

// parseOrderRef validates the order hash and protocol address naming an
// OpenSea order; both also become URL path segments.
func parseOrderRef(orderHash, protocol string) (common.Hash, common.Address, error) {
	b, err := hexutil.Decode(strings.TrimSpace(orderHash))
	if err != nil || len(b) != common.HashLength {
		return common.Hash{}, common.Address{}, fmt.Errorf("invalid order_hash %q: expected a 0x-prefixed 32-byte hex string", orderHash)
	}
	p, err := wallets.ParseAddress(protocol)
	return common.BytesToHash(b), p, err
}

// cancelFormat is the off-chain cancel endpoint: chain, protocol, order hash.
const cancelFormat = "/orders/chain/%s/protocol/%s/%s/cancel"

// openWallet resolves the signing wallet and the OpenSea chain of its
// network, where it trades.
func openWallet(ctx context.Context, address string) (wallets.Wallet, string, error) {
	w, err := onchain.Wallet(ctx, address)
	if err != nil {
		return nil, "", err
	}
	chain, err := chainOf(w.Network())
	return w, chain, err
}

// ensureApproval approves OpenSea's conduit to move the wallet's tokens of
// an NFT contract, unless it already may. It returns the approval
// transaction, or nil when none was needed.
func ensureApproval(ctx context.Context, w wallets.Wallet, nft common.Address) (*common.Hash, error) {
	out, err := wallets.Call(ctx, w.Client(), nft, erc721ABI, "isApprovedForAll", w.Address(), conduit)
	if err != nil {
		return nil, fmt.Errorf("check NFT approval: %w", err)
	}
	if out[0].(bool) {
		return nil, nil
	}
	h, err := onchain.Transact(ctx, w, nft, erc721ABI, nil, "setApprovalForAll", conduit, true)
	if err != nil {
		return nil, fmt.Errorf("NFT approval transaction failed: %w", err)
	}
	return &h, nil
}

// postListing signs a listing with the wallet and posts it to OpenSea. It
// returns the order hash OpenSea reports.
func postListing(ctx context.Context, w wallets.Wallet, chain string, a listingArgs) (string, error) {
	out, err := wallets.Call(ctx, w.Client(), seaport, seaportABI, "getCounter", w.Address())
	if err != nil {
		return "", fmt.Errorf("read Seaport counter: %w", err)
	}
	salt, err := randomSalt()
	if err != nil {
		return "", err
	}
	order := newListing(w.Address(), a, out[0].(*big.Int), salt, time.Now())
	sig, err := w.SignTypedData(ctx, order.typedData(w.Network().ChainID))
	if err != nil {
		return "", fmt.Errorf("sign listing: %w", err)
	}
	data, err := call(ctx, http.MethodPost, "/orders/"+chain+"/seaport/listings", nil, map[string]any{
		"parameters": order, "signature": hexutil.Encode(sig), "protocol_address": seaport.Hex(),
	})
	if err != nil {
		return "", err
	}
	var resp struct {
		OrderHash string `json:"order_hash"`
		Order     struct {
			OrderHash string `json:"order_hash"`
		} `json:"order"`
	}
	_ = json.Unmarshal(data, &resp)
	return cmp.Or(resp.OrderHash, resp.Order.OrderHash, "unknown"), nil
}

type createListingInput struct {
	WalletAddress   string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	ContractAddress string `json:"contract_address" description:"The ERC721 NFT contract address"`
	TokenID         string `json:"token_id" description:"The token ID of the NFT to list"`
	Price           string `json:"price" description:"Listing price in ETH (e.g., '0.5' for 0.5 ETH)"`
	ExpirationHours int    `json:"expiration_hours,omitempty" description:"Listing duration in hours (default 168 = 7 days)"`
}

var createListing = tool.New(tool.Spec{
	Name:  "opensea_create_listing",
	Title: "Create Listing",
	Description: "Create a listing to sell an NFT on OpenSea marketplace. " +
		"Requires the NFT contract address, token ID, and price in ETH. " +
		"The NFT will be approved for OpenSea if not already.",
	TeamOnly: true,
}, func(ctx context.Context, in createListingInput) (tool.Result, error) {
	args, err := parseListing(in.ContractAddress, in.TokenID, in.Price, in.ExpirationHours)
	if err != nil {
		return tool.Result{}, err
	}
	// The wallet determines the network to list on.
	w, chain, err := openWallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	approval, err := ensureApproval(ctx, w, args.nft)
	if err != nil {
		return tool.Result{}, fmt.Errorf("failed to create listing: %w", err)
	}
	orderHash, err := postListing(ctx, w, chain, args)
	if err != nil {
		return tool.Result{}, fmt.Errorf("failed to create listing: %w", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**NFT Listed on OpenSea**\nContract: %s\nToken ID: %s\nPrice: %s %s\nChain: %s\n",
		in.ContractAddress, in.TokenID, in.Price, w.Network().NativeSymbol, chain)
	if approval != nil {
		fmt.Fprintf(&b, "Approval Tx: %s\n", approval.Hex())
	}
	fmt.Fprintf(&b, "Order Hash: %s\n", orderHash)
	return tool.Text(b.String()), nil
})

type buyInput struct {
	WalletAddress   string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	OrderHash       string `json:"order_hash" description:"The order hash of the listing to fulfill (from get_listings)"`
	ProtocolAddress string `json:"protocol_address" description:"The protocol contract address (from get_listings)"`
}

var buyNFT = tool.New(tool.Spec{
	Name:  "opensea_buy_nft",
	Title: "Buy NFT",
	Description: "Buy an NFT by fulfilling a listing on OpenSea. " +
		"Requires the order_hash and protocol_address from get_listings. " +
		"The purchase price (in ETH) will be sent as part of the transaction.",
	TeamOnly: true,
}, func(ctx context.Context, in buyInput) (tool.Result, error) {
	orderHash, protocol, err := parseOrderRef(in.OrderHash, in.ProtocolAddress)
	if err != nil {
		return tool.Result{}, err
	}
	// The wallet determines the network to buy on.
	w, chain, err := openWallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	data, err := call(ctx, http.MethodPost, "/listings/fulfillment_data", nil, map[string]any{
		"listing":   map[string]string{"hash": orderHash.Hex(), "chain": chain, "protocol_address": protocol.Hex()},
		"fulfiller": map[string]string{"address": w.Address().Hex()},
	})
	if err != nil {
		return tool.Result{}, err
	}
	var resp struct {
		FulfillmentData *struct {
			Transaction fulfillmentTx `json:"transaction"`
		} `json:"fulfillment_data"`
	}
	if json.Unmarshal(data, &resp) != nil || resp.FulfillmentData == nil {
		return tool.Result{}, errors.New("failed to get fulfillment data from OpenSea")
	}
	tx := resp.FulfillmentData.Transaction
	calldata, err := tx.calldata()
	if err != nil {
		return tool.Result{}, fmt.Errorf("incomplete transaction data from OpenSea fulfillment: %w", err)
	}
	if !common.IsHexAddress(tx.To) || len(calldata) == 0 {
		return tool.Result{}, errors.New("incomplete transaction data from OpenSea fulfillment")
	}
	wei, err := quantity(tx.Value)
	if err != nil {
		return tool.Result{}, fmt.Errorf("invalid transaction value from OpenSea fulfillment: %w", err)
	}
	h, err := onchain.Send(ctx, w, wallets.TxRequest{To: common.HexToAddress(tx.To), Value: wei, Data: calldata})
	if err != nil {
		return tool.Result{}, fmt.Errorf("purchase transaction failed: %w", err)
	}
	return tool.Text(fmt.Sprintf("**NFT Purchased on OpenSea**\nOrder Hash: %s\nTx: %s\nChain: %s",
		in.OrderHash, h.Hex(), chain)), nil
})

var cancelListing = tool.New(tool.Spec{
	Name:  "opensea_cancel_listing",
	Title: "Cancel Listing",
	Description: "Cancel an existing NFT listing on OpenSea. " +
		"This is an off-chain cancellation — no gas required. " +
		"Requires the order_hash, protocol_address, and chain from get_listings. " +
		"Note: cancellation may not be effective if a fulfillment " +
		"signature was already issued.",
}, func(ctx context.Context, in struct {
	OrderHash       string `json:"order_hash" description:"The order hash of the listing to cancel"`
	ProtocolAddress string `json:"protocol_address" description:"The protocol contract address (from get_listings)"`
	Chain           string `json:"chain" description:"The blockchain name (e.g., 'ethereum', 'matic', 'base', 'arbitrum')"`
}) (tool.Result, error) {
	orderHash, protocol, err := parseOrderRef(in.OrderHash, in.ProtocolAddress)
	if err != nil {
		return tool.Result{}, err
	}
	path, err := apiPath(cancelFormat, "chain", in.Chain, "protocol_address", protocol.Hex(), "order_hash", orderHash.Hex())
	if err != nil {
		return tool.Result{}, err
	}
	if _, err := call(ctx, http.MethodPost, path, nil, nil); err != nil {
		return tool.Result{}, fmt.Errorf("failed to cancel listing: %w", err)
	}
	return tool.Text(fmt.Sprintf("**Listing Cancelled on OpenSea**\nOrder Hash: %s\nChain: %s", in.OrderHash, in.Chain)), nil
})

type updateListingInput struct {
	WalletAddress   string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	OrderHash       string `json:"order_hash" description:"The order hash of the listing to update"`
	ProtocolAddress string `json:"protocol_address" description:"The protocol contract address (from get_listings)"`
	ContractAddress string `json:"contract_address" description:"The ERC721 NFT contract address"`
	TokenID         string `json:"token_id" description:"The token ID of the listed NFT"`
	NewPrice        string `json:"new_price" description:"New listing price in ETH (e.g., '0.5' for 0.5 ETH)"`
	ExpirationHours int    `json:"expiration_hours,omitempty" description:"New listing duration in hours (default 168 = 7 days)"`
}

var updateListing = tool.New(tool.Spec{
	Name:  "opensea_update_listing",
	Title: "Update Listing",
	Description: "Update the price of an existing NFT listing on OpenSea. " +
		"This cancels the old listing and creates a new one with the new price. " +
		"Requires the old order details and the new price.",
	TeamOnly: true,
}, func(ctx context.Context, in updateListingInput) (tool.Result, error) {
	// Validate everything before cancelling, so a bad argument leaves the
	// old listing in place.
	args, err := parseListing(in.ContractAddress, in.TokenID, in.NewPrice, in.ExpirationHours)
	if err != nil {
		return tool.Result{}, err
	}
	orderHash, protocol, err := parseOrderRef(in.OrderHash, in.ProtocolAddress)
	if err != nil {
		return tool.Result{}, err
	}
	// The wallet determines the network: the OpenSea chain must match the
	// network the order is signed for.
	w, chain, err := openWallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	// The offerer's signature authorizes the cancel; OpenSea otherwise
	// checks the API key's own account, which never owns team listings.
	sig, err := w.SignTypedData(ctx, cancelTypedData(w.Network().ChainID, protocol, orderHash))
	if err != nil {
		return tool.Result{}, fmt.Errorf("sign cancellation: %w", err)
	}
	path := fmt.Sprintf(cancelFormat, chain, protocol.Hex(), orderHash.Hex())
	if _, err := call(ctx, http.MethodPost, path, nil, map[string]string{"offererSignature": hexutil.Encode(sig)}); err != nil {
		return tool.Result{}, fmt.Errorf("failed to cancel old listing: %w", err)
	}
	newHash, err := postListing(ctx, w, chain, args)
	if err != nil {
		return tool.Result{}, fmt.Errorf("old listing cancelled, but the new listing failed: %w", err)
	}
	return tool.Text(fmt.Sprintf("**Listing Updated on OpenSea**\nOld Order: %s (cancelled)\nContract: %s\nToken ID: %s\n"+
		"New Price: %s %s\nChain: %s\nNew Order Hash: %s\n",
		in.OrderHash, in.ContractAddress, in.TokenID, in.NewPrice, w.Network().NativeSymbol, chain, newHash)), nil
})
