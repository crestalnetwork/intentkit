package moralis

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/moralisapi"
)

const (
	defaultNFTLimit = 100
	// maxDescription caps an NFT description in the output.
	maxDescription = 500
	// maxDataURI caps inline data: URIs (on-chain SVG images can be tens
	// of KB of base64 the model cannot use).
	maxDataURI = 64
)

type nftInput struct {
	Address           string `json:"address" description:"Wallet address."`
	ChainID           int64  `json:"chain_id,omitempty" description:"Chain ID (all chains if empty)."`
	IncludeSolana     bool   `json:"include_solana,omitempty" description:"Include Solana NFTs."`
	SolanaNetwork     string `json:"solana_network,omitempty" description:"Solana network: mainnet or devnet." enum:"mainnet,devnet"`
	Limit             int    `json:"limit,omitempty" description:"Max NFTs to return."`
	NormalizeMetadata *bool  `json:"normalize_metadata,omitempty" description:"Normalize metadata."`
}

// nftMetadata is both the decoded subset of NFT metadata and its output.
type nftMetadata struct {
	Name         string          `json:"name,omitempty"`
	Description  string          `json:"description,omitempty"`
	Image        string          `json:"image,omitempty"`
	AnimationURL string          `json:"animation_url,omitempty"`
	Attributes   json.RawMessage `json:"attributes,omitempty"`
	ExternalURL  string          `json:"external_url,omitempty"`
}

type nftItem struct {
	TokenID      string             `json:"token_id"`
	TokenAddress string             `json:"token_address"`
	ContractType string             `json:"contract_type,omitempty"`
	Name         string             `json:"name,omitempty"`
	Symbol       string             `json:"symbol,omitempty"`
	OwnerOf      string             `json:"owner_of"`
	Metadata     *nftMetadata       `json:"metadata,omitempty"`
	FloorPrice   *moralisapi.Number `json:"floor_price,omitempty"`
	Chain        string             `json:"chain"`
}

// nftBatch is the NFTs found on one chain.
type nftBatch struct {
	items  []nftItem
	count  int
	cursor string
}

// evmNFTs reads one page of /{address}/nft on chain.
func evmNFTs(ctx context.Context, address, chain string, limit int, normalize bool) (nftBatch, error) {
	var page struct {
		Total  *moralisapi.Int `json:"total"`
		Cursor string          `json:"cursor"`
		Result []struct {
			TokenID      string             `json:"token_id"`
			TokenAddress string             `json:"token_address"`
			ContractType string             `json:"contract_type"`
			Name         string             `json:"name"`
			Symbol       string             `json:"symbol"`
			OwnerOf      string             `json:"owner_of"`
			Metadata     json.RawMessage    `json:"metadata"`
			FloorPrice   *moralisapi.Number `json:"floor_price"`
		} `json:"result"`
	}
	q := moralisapi.Query{}.
		Set("chain", chain).
		Set("limit", limit).
		Set("normalizeMetadata", normalize)
	if err := moralisapi.Get(ctx, moralisapi.Path(address, "nft"), q, &page); err != nil {
		return nftBatch{}, err
	}
	// v2.2 usually leaves total null; count the page then.
	b := nftBatch{count: len(page.Result), cursor: page.Cursor}
	if page.Total != nil {
		b.count = int(*page.Total)
	}
	for _, n := range page.Result {
		b.items = append(b.items, nftItem{
			TokenID: n.TokenID, TokenAddress: n.TokenAddress, ContractType: n.ContractType,
			Name: n.Name, Symbol: n.Symbol, OwnerOf: cmp.Or(n.OwnerOf, address),
			Metadata: parseMetadata(n.Metadata), FloorPrice: n.FloorPrice, Chain: chain,
		})
	}
	return b, nil
}

// solanaNFTBatch lists up to limit Solana NFTs, identified by their mint.
func solanaNFTBatch(ctx context.Context, network, address string, limit int) (nftBatch, error) {
	nfts, err := solanaNFTs(ctx, network, address)
	if err != nil {
		return nftBatch{}, err
	}
	nfts = nfts[:min(limit, len(nfts))]
	b := nftBatch{count: len(nfts)}
	for _, n := range nfts {
		b.items = append(b.items, nftItem{
			TokenID: n.Mint, TokenAddress: n.Mint, Name: n.Name, Symbol: n.Symbol,
			OwnerOf: address, Metadata: parseMetadata(n.Metadata), Chain: solanaChain,
		})
	}
	return b, nil
}

var fetchNftPortfolio = tool.New(tool.Spec{
	Name:        "moralis_fetch_nft_portfolio",
	Title:       "Fetch NFT Portfolio",
	Description: "Fetch NFT holdings for a wallet, including metadata and floor prices.",
	Parallel:    true,
}, func(ctx context.Context, in nftInput) (tool.Result, error) {
	network, err := solanaNetwork(in.SolanaNetwork)
	if err != nil {
		return tool.Result{}, err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = defaultNFTLimit
	}
	// One chain gets the whole limit; all chains split it.
	ids, perChain := []int64{in.ChainID}, limit
	if in.ChainID == 0 {
		ids = chainIDs(nil)
		perChain = max(1, limit/len(ids))
	}
	normalize := moralisapi.Or(in.NormalizeMetadata, true)
	results, err := fanOut(sources(in.Address, ids, in.IncludeSolana), func(chain string) (nftBatch, error) {
		if chain == solanaChain {
			return solanaNFTBatch(ctx, network, in.Address, limit)
		}
		return evmNFTs(ctx, in.Address, chain, perChain, normalize)
	})
	if err != nil {
		return tool.Result{}, err
	}
	out := struct {
		Address    string    `json:"address"`
		NFTs       []nftItem `json:"nfts"`
		TotalCount int       `json:"total_count"`
		Chains     []string  `json:"chains"`
		Cursor     string    `json:"cursor,omitempty"`
	}{Address: in.Address, NFTs: []nftItem{}, Chains: []string{}}
	for _, r := range results {
		if r.err != nil {
			continue
		}
		out.Chains = append(out.Chains, r.chain)
		out.TotalCount += r.val.count
		out.Cursor = cmp.Or(r.val.cursor, out.Cursor)
		out.NFTs = append(out.NFTs, r.val.items...)
	}
	return tool.JSON(out)
})

// parseMetadata reads NFT metadata, which Moralis returns as a JSON string
// (EVM) or object (Solana). Unusable metadata yields nil, like the Python
// tool.
func parseMetadata(raw json.RawMessage) *nftMetadata {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil
		}
		raw = bytes.TrimSpace([]byte(s))
	}
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var md nftMetadata
	if json.Unmarshal(raw, &md) != nil {
		return nil
	}
	md.Description = tool.Truncate(md.Description, maxDescription)
	md.Image, md.AnimationURL = clipDataURI(md.Image), clipDataURI(md.AnimationURL)
	md.Attributes = nonNull(md.Attributes)
	return &md
}

func clipDataURI(s string) string {
	if strings.HasPrefix(s, "data:") {
		return tool.Truncate(s, maxDataURI)
	}
	return s
}
