// Package opensea reads NFT collections, listings, offers and events from
// the OpenSea API and trades NFTs on the Seaport protocol with team
// wallets: listing (EIP-712 signed orders), buying and canceling.
package opensea

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed opensea.svg
var icon []byte

// apiURL is the OpenSea API root; a variable so tests can point it at a fake.
var apiURL = "https://api.opensea.io/api/v2"

// Read tools share a per-user limit of 30 calls a minute.
const (
	readLimit  = 30
	readWindow = time.Minute
)

func init() {
	tool.Register(&tool.Toolset{
		Name:  "opensea",
		Title: "OpenSea",
		Description: "Integration with OpenSea marketplace API for NFT collection data, listings, offers, events, " +
			"and marketplace operations (buy, list, cancel, update)",
		Tags:      []string{"NFT"},
		Wallet:    true,
		Icon:      "opensea.svg",
		IconData:  icon,
		Available: func(env *tool.Env) bool { return env.Config.Tools.OpenSea != "" },
		Tools: []*tool.Tool{
			getCollection, getCollectionStats, getNFT, getListings, getOffers, getEvents, getNFTsByAccount,
			createListing, buyNFT, cancelListing, updateListing,
		},
	})
}

// call performs an OpenSea API request and returns the JSON response body.
func call(ctx context.Context, method, path string, query url.Values, body any) ([]byte, error) {
	env := tool.ScopeFrom(ctx).Env
	key := env.Config.Tools.OpenSea
	if key == "" {
		return nil, errors.New("OpenSea API key is not configured")
	}
	data, err := tool.Do(ctx, env.HTTP, tool.Request{
		Method: method, URL: apiURL + path, Query: query, Body: body,
		Headers: map[string]string{"X-API-Key": key},
	})
	if err != nil {
		var he *tool.HTTPError
		if errors.As(err, &he) {
			return nil, fmt.Errorf("OpenSea API request failed (HTTP %d): %s", he.Status, he.Body)
		}
		return nil, fmt.Errorf("failed to connect to OpenSea API: %w", err)
	}
	if !json.Valid(data) {
		return nil, errors.New("failed to parse OpenSea API response")
	}
	return data, nil
}

// apiPath fills the %s verbs of format with path segments taken from tool
// input, given as name/value pairs; segments are escaped and may not be
// empty or dot segments.
func apiPath(format string, nameValues ...string) (string, error) {
	segs := make([]any, 0, len(nameValues)/2)
	for i := 0; i+1 < len(nameValues); i += 2 {
		v := nameValues[i+1]
		if v == "" || v == "." || v == ".." {
			return "", fmt.Errorf("%s is required", nameValues[i])
		}
		segs = append(segs, url.PathEscape(v))
	}
	return fmt.Sprintf(format, segs...), nil
}

// limit applies a default and checks the allowed range.
func limit(v, def, maxV int) (string, error) {
	if v == 0 {
		v = def
	}
	if v < 1 || v > maxV {
		return "", fmt.Errorf("limit must be between 1 and %d", maxV)
	}
	return strconv.Itoa(v), nil
}

// readTool builds a read-only tool under the shared per-user limit.
func readTool[In any](spec tool.Spec, run func(context.Context, In) (tool.Result, error)) *tool.Tool {
	spec.Parallel = true
	return tool.New(spec, func(ctx context.Context, in In) (tool.Result, error) {
		if err := tool.RateLimit(ctx, tool.UserKey(ctx, "opensea"), readLimit, readWindow); err != nil {
			return tool.Result{}, err
		}
		return run(ctx, in)
	})
}

// get returns a GET response as the tool result; path is apiPath's.
func get(ctx context.Context, query url.Values, format string, nameValues ...string) (tool.Result, error) {
	path, err := apiPath(format, nameValues...)
	if err != nil {
		return tool.Result{}, err
	}
	data, err := call(ctx, http.MethodGet, path, query, nil)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Text(string(data)), nil
}

type slugInput struct {
	Slug string `json:"slug" description:"The collection slug (e.g., 'boredapeyachtclub')"`
}

var getCollection = readTool(tool.Spec{
	Name:  "opensea_get_collection",
	Title: "Get Collection",
	Description: "Get detailed information about an NFT collection on OpenSea, " +
		"including name, description, image, social links, and contract addresses. " +
		"Use the collection slug (not the contract address).",
}, func(ctx context.Context, in struct {
	Slug string `json:"slug" description:"The collection slug (e.g., 'boredapeyachtclub', 'cryptopunks')"`
}) (tool.Result, error) {
	return get(ctx, nil, "/collections/%s", "slug", in.Slug)
})

var getCollectionStats = readTool(tool.Spec{
	Name:  "opensea_get_collection_stats",
	Title: "Get Collection Stats",
	Description: "Get statistics for an NFT collection on OpenSea, " +
		"including floor price, total volume, total supply, " +
		"number of owners, and average price.",
}, func(ctx context.Context, in slugInput) (tool.Result, error) {
	return get(ctx, nil, "/collections/%s/stats", "slug", in.Slug)
})

var getNFT = readTool(tool.Spec{
	Name:  "opensea_get_nft",
	Title: "Get NFT",
	Description: "Get detailed information about a specific NFT on OpenSea, " +
		"including metadata, traits, rarity, and collection info. " +
		"Requires the chain name, contract address, and token ID.",
}, func(ctx context.Context, in struct {
	Chain      string `json:"chain" description:"The blockchain name (e.g., 'ethereum', 'matic', 'base', 'arbitrum', 'optimism')"`
	Address    string `json:"address" description:"The NFT contract address"`
	Identifier string `json:"identifier" description:"The token ID of the NFT"`
}) (tool.Result, error) {
	return get(ctx, nil, "/chain/%s/contract/%s/nfts/%s", "chain", in.Chain, "address", in.Address, "identifier", in.Identifier)
})

// collectionOrders lists a collection's listings or offers (format holds
// the slug) without their verbose protocol_data.
func collectionOrders(ctx context.Context, format, listKey, slug string, maxItems int) (tool.Result, error) {
	n, err := limit(maxItems, 20, 50)
	if err != nil {
		return tool.Result{}, err
	}
	res, err := get(ctx, url.Values{"limit": {n}}, format, "slug", slug)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Text(string(dropProtocolData([]byte(res.Text), listKey))), nil
}

// dropProtocolData removes protocol_data from each item of body[listKey];
// other shapes are returned unchanged.
func dropProtocolData(body []byte, listKey string) []byte {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return body
	}
	var items []map[string]json.RawMessage
	if raw, ok := top[listKey]; !ok || json.Unmarshal(raw, &items) != nil {
		return body
	}
	for _, it := range items {
		delete(it, "protocol_data")
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return body
	}
	top[listKey] = raw
	out, err := json.Marshal(top)
	if err != nil {
		return body
	}
	return out
}

var getListings = readTool(tool.Spec{
	Name:  "opensea_get_listings",
	Title: "Get Listings",
	Description: "Get the best active listings for an NFT collection on OpenSea, " +
		"sorted by price ascending. Returns listing price, seller, " +
		"expiration time, and order hash for each listing.",
}, func(ctx context.Context, in struct {
	Slug  string `json:"slug" description:"The collection slug (e.g., 'boredapeyachtclub')"`
	Limit int    `json:"limit,omitempty" description:"Number of listings to return (1-50, default 20)"`
}) (tool.Result, error) {
	return collectionOrders(ctx, "/listings/collection/%s/best", "listings", in.Slug, in.Limit)
})

var getOffers = readTool(tool.Spec{
	Name:  "opensea_get_offers",
	Title: "Get Offers",
	Description: "Get offers for an NFT collection on OpenSea, " +
		"including offer price, bidder, and expiration time.",
}, func(ctx context.Context, in struct {
	Slug  string `json:"slug" description:"The collection slug (e.g., 'boredapeyachtclub')"`
	Limit int    `json:"limit,omitempty" description:"Number of offers to return (1-50, default 20)"`
}) (tool.Result, error) {
	return collectionOrders(ctx, "/offers/collection/%s", "offers", in.Slug, in.Limit)
})

var getEvents = readTool(tool.Spec{
	Name:  "opensea_get_events",
	Title: "Get Events",
	Description: "Get marketplace events for an NFT collection on OpenSea, " +
		"including sales, listings, offers, transfers, and cancellations. " +
		"Can filter by event type.",
}, func(ctx context.Context, in struct {
	Slug      string `json:"slug" description:"The collection slug (e.g., 'boredapeyachtclub')"`
	EventType string `json:"event_type,omitempty" description:"Filter by event type: 'sale', 'listing', 'offer', 'transfer', 'cancel'. Leave empty for all events."`
	Limit     int    `json:"limit,omitempty" description:"Number of events to return (1-50, default 20)"`
}) (tool.Result, error) {
	n, err := limit(in.Limit, 20, 50)
	if err != nil {
		return tool.Result{}, err
	}
	query := url.Values{"limit": {n}}
	if in.EventType != "" {
		query.Set("event_type", in.EventType)
	}
	return get(ctx, query, "/events/collection/%s", "slug", in.Slug)
})

var getNFTsByAccount = readTool(tool.Spec{
	Name:  "opensea_get_nfts_by_account",
	Title: "Get NFTs by Account",
	Description: "Get NFTs owned by an account address on a specific blockchain via OpenSea. " +
		"Can optionally filter by collection slug. " +
		"Returns NFT metadata including name, image, and collection info.",
}, func(ctx context.Context, in struct {
	Chain      string `json:"chain" description:"The blockchain name (e.g., 'ethereum', 'matic', 'base', 'arbitrum', 'optimism')"`
	Address    string `json:"address" description:"The account address to query"`
	Collection string `json:"collection,omitempty" description:"Optional collection slug to filter results"`
	Limit      int    `json:"limit,omitempty" description:"Number of NFTs to return (1-200, default 50)"`
}) (tool.Result, error) {
	n, err := limit(in.Limit, 50, 200)
	if err != nil {
		return tool.Result{}, err
	}
	query := url.Values{"limit": {n}}
	if in.Collection != "" {
		query.Set("collection", in.Collection)
	}
	return get(ctx, query, "/chain/%s/account/%s/nfts", "chain", in.Chain, "address", in.Address)
})
