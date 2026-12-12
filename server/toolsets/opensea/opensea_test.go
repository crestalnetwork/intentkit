package opensea

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// newEnv is a tool environment with an OpenSea key.
func newEnv(t *testing.T) *tool.Env {
	env := tooltest.Env(t)
	env.Config.Tools.OpenSea = "os-key"
	return env
}

// serve points the API at h.
func serve(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	old := apiURL
	apiURL = srv.URL
	t.Cleanup(func() { apiURL = old })
}

func setup(t *testing.T, h http.HandlerFunc) *tool.Env {
	serve(t, h)
	return newEnv(t)
}

func run(t *testing.T, ctx context.Context, tl *tool.Tool, in any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("opensea")
	require.True(t, ok)
	assert.Equal(t, "OpenSea", ts.Title)
	assert.Equal(t, []string{"NFT"}, ts.Tags)
	assert.True(t, ts.Wallet)
	assert.NotEmpty(t, ts.IconData)
	env := tooltest.Env(t)
	assert.False(t, ts.IsAvailable(env))
	env.Config.Tools.OpenSea = "k"
	assert.True(t, ts.IsAvailable(env))

	var names []string
	teamOnly := map[string]bool{}
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		if tl.TeamOnly {
			teamOnly[tl.Name] = true
		}
		assert.Equal(t, strings.HasPrefix(tl.Name, "opensea_get_"), tl.Parallel, tl.Name)
		if p, ok := tl.Info().Parameters["wallet_address"]; ok {
			assert.Equal(t, wallets.AddressArgDescription, p.(map[string]any)["description"])
		}
	}
	assert.Equal(t, []string{
		"opensea_get_collection", "opensea_get_collection_stats", "opensea_get_nft", "opensea_get_listings",
		"opensea_get_offers", "opensea_get_events", "opensea_get_nfts_by_account", "opensea_create_listing",
		"opensea_buy_nft", "opensea_cancel_listing", "opensea_update_listing",
	}, names)
	assert.Equal(t, map[string]bool{"opensea_create_listing": true, "opensea_buy_nft": true, "opensea_update_listing": true}, teamOnly)
}

func TestReadTools(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "os-key", r.Header.Get("X-API-Key"))
		assert.Equal(t, http.MethodGet, r.Method)
		q := r.URL.Query()
		switch r.URL.EscapedPath() {
		case "/collections/boredapeyachtclub":
			_, _ = w.Write([]byte(`{"collection":"boredapeyachtclub"}`))
		case "/collections/boredapeyachtclub/stats":
			_, _ = w.Write([]byte(`{"total":{"floor_price":12.5}}`))
		case "/chain/ethereum/contract/0xabc/nfts/42":
			_, _ = w.Write([]byte(`{"nft":{"identifier":"42"}}`))
		case "/listings/collection/azuki/best":
			assert.Equal(t, "20", q.Get("limit"))
			_, _ = w.Write([]byte(`{"listings":[{"order_hash":"0x1","protocol_data":{"big":true}},{"order_hash":"0x2"}],"next":"c"}`))
		case "/offers/collection/azuki":
			assert.Equal(t, "5", q.Get("limit"))
			_, _ = w.Write([]byte(`{"offers":[{"order_hash":"0x3","protocol_data":{}}]}`))
		case "/events/collection/azuki":
			assert.Equal(t, "sale", q.Get("event_type"))
			_, _ = w.Write([]byte(`{"asset_events":[]}`))
		case "/chain/base/account/0xdef/nfts":
			assert.Equal(t, "50", q.Get("limit"))
			assert.Equal(t, "azuki", q.Get("collection"))
			_, _ = w.Write([]byte(`{"nfts":[]}`))
		case "/collections/a%2Fb":
			http.Error(w, `{"errors":["not found"]}`, http.StatusNotFound)
		default:
			t.Errorf("unexpected path %s", r.URL.EscapedPath())
		}
	})
	ctx := tooltest.Context(env)
	for _, c := range []struct {
		tl   *tool.Tool
		in   map[string]any
		want string
	}{
		{getCollection, map[string]any{"slug": "boredapeyachtclub"}, `{"collection":"boredapeyachtclub"}`},
		{getCollectionStats, map[string]any{"slug": "boredapeyachtclub"}, `{"total":{"floor_price":12.5}}`},
		{getNFT, map[string]any{"chain": "ethereum", "address": "0xabc", "identifier": "42"}, `{"nft":{"identifier":"42"}}`},
		{getListings, map[string]any{"slug": "azuki"}, `{"listings":[{"order_hash":"0x1"},{"order_hash":"0x2"}],"next":"c"}`},
		{getOffers, map[string]any{"slug": "azuki", "limit": 5}, `{"offers":[{"order_hash":"0x3"}]}`},
		{getEvents, map[string]any{"slug": "azuki", "event_type": "sale"}, `{"asset_events":[]}`},
		{getNFTsByAccount, map[string]any{"chain": "base", "address": "0xdef", "collection": "azuki"}, `{"nfts":[]}`},
	} {
		text, isErr := run(t, ctx, c.tl, c.in)
		require.False(t, isErr, text)
		assert.JSONEq(t, c.want, text, c.tl.Name)
	}

	text, isErr := run(t, ctx, getCollection, map[string]any{"slug": "a/b"})
	assert.True(t, isErr)
	assert.Contains(t, text, `OpenSea API request failed (HTTP 404): {"errors":["not found"]}`)

	for _, bad := range []map[string]any{{"slug": ".."}, {"slug": "azuki", "limit": 51}} {
		text, isErr = run(t, ctx, getListings, bad)
		assert.True(t, isErr, text)
	}
}

func TestMissingKey(t *testing.T) {
	env := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("no request without a key") })
	env.Config.Tools.OpenSea = ""
	text, isErr := run(t, tooltest.Context(env), getCollection, map[string]any{"slug": "x"})
	assert.True(t, isErr)
	assert.Contains(t, text, "OpenSea API key is not configured")
}

// Golden vectors made with eth_account 0.14 (the Python tools' signer) for
// the web3 docs test key vectorKey, whose address is vectorAddr.
const (
	vectorKey     = "4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318"
	vectorAddr    = "0x2c7536E3605D9C16a7a3D7b1898e529396a65c23"
	vecOrderHash  = "0xb17f047eda6e718619a262978ee9c5ec94f2ef537b23b8d8278881f7072778d5"
	vecOrderSig   = "0x54fdd358c69f43e6ef2185f33e8e768e7e3552ffb0c22b3a6a22393cdfc4274f02e9a1413fa467f8e6165f3e70d9b792c3848d3ca7c1a32f40050bd54ab4ba821b"
	vecCancelHash = "0xddfda3dea9fb7b346b397d5e28fb131d1b85f3c9853bdc1ce376f52c37d21e55"
	vecCancelSig  = "0x4224a2649c29846748e435ab150d4519a94c2335245397678095b80ea01f31ef5bfd03630787eacf57c3f19d308206526557c7d22de16677fc88f8fa2512d8c41b"
)

func signVector(t *testing.T, td apitypes.TypedData) (common.Hash, string) {
	t.Helper()
	h, err := wallets.TypedDataHash(td)
	require.NoError(t, err)
	key, err := crypto.HexToECDSA(vectorKey)
	require.NoError(t, err)
	sig, err := crypto.Sign(h[:], key)
	require.NoError(t, err)
	sig[64] += 27
	return h, hexutil.Encode(sig)
}

func TestListingSignatureMatchesPython(t *testing.T) {
	salt, _ := new(big.Int).SetString("3D2C6F1B5E8A9C0D7F4E2B1A0C9D8E7F6A5B4C3D2E1F0A9B8C7D6E5F4A3B2C1D", 16)
	order := newListing(common.HexToAddress(vectorAddr), listingArgs{nft: common.HexToAddress("0xBC4CA0EdA7647A8aB7C2061c2E118A18a936f13D"),
		tokenID: big.NewInt(1234), price: big.NewInt(500000000000000000), hours: 168}, big.NewInt(7), salt, time.Unix(1700000000, 0))
	assert.Equal(t, "487500000000000000", order.Consideration[0].StartAmount)
	assert.Equal(t, "12500000000000000", order.Consideration[1].EndAmount)
	assert.Equal(t, "1700604800", order.EndTime)

	h, sig := signVector(t, order.typedData(8453))
	assert.Equal(t, vecOrderHash, h.Hex())
	assert.Equal(t, vecOrderSig, sig)

	h, sig = signVector(t, cancelTypedData(8453, seaport, common.HexToHash(strings.Repeat("ab", 32))))
	assert.Equal(t, vecCancelHash, h.Hex())
	assert.Equal(t, vecCancelSig, sig)
}

func TestSeaportSelectors(t *testing.T) {
	for name, sel := range map[string]string{
		"getCounter":                         "0xf07ec373",
		"fulfillBasicOrder":                  "0xfb0f3ee1",
		"fulfillBasicOrder_efficient_6GL6yc": "0x00000000",
		"fulfillOrder":                       "0xb3a34c4c",
		"fulfillAdvancedOrder":               "0xe7acab24",
	} {
		assert.Equal(t, sel, hexutil.Encode(seaportABI.Methods[name].ID), name)
	}
}

const basicOrderFunction = "fulfillBasicOrder_efficient_6GL6yc((address,uint256,uint256,address,address,address,uint256,uint256," +
	"uint8,uint256,uint256,bytes32,uint256,bytes32,bytes32,uint256,(uint256,address)[],bytes))"

// basicOrderInput is fulfillment input_data in OpenSea's decoded shape.
const basicOrderInput = `{"parameters":{
 "considerationToken":"0x0000000000000000000000000000000000000000","considerationIdentifier":"0",
 "considerationAmount":"975000000000000","offerer":"0x2c7536E3605D9C16a7a3D7b1898e529396a65c23",
 "zone":"0x000056F7000000EcE9003ca63978907a00FFD100","offerToken":"0xBC4CA0EdA7647A8aB7C2061c2E118A18a936f13D",
 "offerIdentifier":"1234","offerAmount":"1","basicOrderType":2,"startTime":"1700000000","endTime":1700604800,
 "zoneHash":"0x0000000000000000000000000000000000000000000000000000000000000000","salt":"0x1f",
 "offererConduitKey":"0x0000007b02230091a7ed01230072f7006a004d60a8d4e71d599b8104250f0000",
 "fulfillerConduitKey":"0x0000007b02230091a7ed01230072f7006a004d60a8d4e71d599b8104250f0000",
 "totalOriginalAdditionalRecipients":"1",
 "additionalRecipients":[{"amount":"25000000000000","recipient":"0x0000a26b00c1F0DF003000390027140000fAa719"}],
 "signature":"0x1234"}}`

func TestFulfillmentCalldata(t *testing.T) {
	data, err := fulfillmentTx{Function: basicOrderFunction, InputData: json.RawMessage(basicOrderInput)}.calldata()
	require.NoError(t, err)
	assert.Equal(t, []byte{0, 0, 0, 0}, data[:4])
	m := seaportABI.Methods["fulfillBasicOrder_efficient_6GL6yc"]
	out, err := m.Inputs.Unpack(data[4:])
	require.NoError(t, err)
	b, err := json.Marshal(out[0])
	require.NoError(t, err)
	var p map[string]any
	require.NoError(t, json.Unmarshal(b, &p))
	assert.Equal(t, float64(975000000000000), p["considerationAmount"])
	assert.Equal(t, float64(1700604800), p["endTime"])
	assert.Equal(t, float64(2), p["basicOrderType"])
	assert.Equal(t, float64(31), p["salt"])
	assert.Equal(t, "EjQ=", p["signature"], "0x1234 (bytes marshal as base64)")
	assert.Equal(t, "0x0000a26b00c1f0df003000390027140000faa719",
		strings.ToLower(p["additionalRecipients"].([]any)[0].(map[string]any)["recipient"].(string)))

	// Raw calldata passes through.
	data, err = fulfillmentTx{Function: "whatever()", InputData: json.RawMessage(`{"data":"0xabcdef"}`)}.calldata()
	require.NoError(t, err)
	assert.Equal(t, []byte{0xab, 0xcd, 0xef}, data)

	// A signature that differs from the ABI is never packed.
	_, err = fulfillmentTx{Function: "fulfillBasicOrder_efficient_6GL6yc((address))", InputData: json.RawMessage(basicOrderInput)}.calldata()
	assert.ErrorContains(t, err, "unsupported fulfillment function")
	_, err = fulfillmentTx{Function: basicOrderFunction, InputData: json.RawMessage(`{"parameters":{}}`)}.calldata()
	assert.ErrorContains(t, err, "missing field considerationToken")
}

func TestQuantity(t *testing.T) {
	for raw, want := range map[string]string{`1000000000000000`: "1000000000000000", `"0x10"`: "16", `null`: "0", ``: "0",
		`"25"`: "25", `1e+21`: "1000000000000000000000"} {
		got, err := quantity(json.RawMessage(raw))
		require.NoError(t, err, raw)
		assert.Equal(t, want, got.String(), raw)
	}
	_, err := quantity(json.RawMessage(`1.5`))
	assert.Error(t, err)
}

// Contract stubs on the simulated chain.
var (
	nftAddr = common.HexToAddress("0xBC4CA0EdA7647A8aB7C2061c2E118A18a936f13D")
	// seaportStub answers every call (getCounter, fulfillment) with 7 and
	// keeps the value sent.
	seaportStub = common.FromHex("6007" + "6000" + "52" + "6020" + "6000" + "f3")
	// nftStub stores the flag of setApprovalForAll; every other call
	// (isApprovedForAll) returns it.
	nftStub = common.FromHex("6000" + "35" + "60e0" + "1c" + // selector := calldata[0:4]
		"63a22cb465" + "14" + "601a" + "57" + // if selector == setApprovalForAll: jump 0x1a
		"6000" + "54" + "6000" + "52" + "6020" + "6000" + "f3" + // return sload(0)
		"5b" + "6024" + "35" + "6000" + "55" + "00") // 0x1a: sstore(0, approved)
)

// useChain serves the wallet of a simulated chain standing in for Base,
// with the Seaport and NFT stubs.
func useChain(t *testing.T, env *tool.Env) *chaintest.Chain {
	t.Helper()
	c := chaintest.New(t, chaintest.Config{Env: env, NetworkID: "base-mainnet", Alloc: types.GenesisAlloc{
		seaport: chaintest.Code(seaportStub),
		nftAddr: chaintest.Code(nftStub),
	}})
	c.Install(t)
	return c
}

// recovers reports whether sig over td was made by signer.
func recovers(t *testing.T, td apitypes.TypedData, sig string, signer common.Address) bool {
	t.Helper()
	h, err := wallets.TypedDataHash(td)
	require.NoError(t, err)
	b, err := hexutil.Decode(sig)
	require.NoError(t, err)
	require.Len(t, b, 65)
	b[64] -= 27
	pub, err := crypto.SigToPub(h[:], b)
	require.NoError(t, err)
	return crypto.PubkeyToAddress(*pub) == signer
}

func listingHandler(t *testing.T, posted *atomic.Int32, owner common.Address) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/orders/base/seaport/listings", r.URL.Path)
		var body struct {
			Parameters      orderComponents `json:"parameters"`
			Signature       string          `json:"signature"`
			ProtocolAddress string          `json:"protocol_address"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		p := body.Parameters
		assert.Equal(t, seaport.Hex(), body.ProtocolAddress)
		assert.Equal(t, owner.Hex(), p.Offerer)
		assert.Equal(t, "7", p.Counter, "the counter is read from Seaport")
		assert.Equal(t, 2, p.TotalOriginalConsiderationItems)
		assert.Equal(t, "975000000000000000", p.Consideration[0].StartAmount)
		assert.Equal(t, "25000000000000000", p.Consideration[1].StartAmount)
		assert.True(t, recovers(t, p.typedData(1337), body.Signature, owner), "signed by the wallet")
		posted.Add(1)
		_, _ = w.Write([]byte(`{"order":{"order_hash":"0xfeed"}}`))
	}
}

func TestCreateListing(t *testing.T) {
	chain := useChain(t, newEnv(t))
	var posted atomic.Int32
	serve(t, listingHandler(t, &posted, chain.Addr))
	ctx := chain.Context()
	in := map[string]any{"wallet_address": chain.Addr.Hex(), "contract_address": nftAddr.Hex(),
		"token_id": "1234", "price": "1"}
	text, isErr := run(t, ctx, createListing, in)
	require.False(t, isErr, text)
	assert.Contains(t, text, "**NFT Listed on OpenSea**\nContract: "+nftAddr.Hex()+"\nToken ID: 1234\nPrice: 1 ETH\nChain: base\nApproval Tx: 0x")
	assert.True(t, strings.HasSuffix(text, "Order Hash: 0xfeed\n"), text)

	// The conduit stays approved: no second approval.
	text, isErr = run(t, ctx, createListing, in)
	require.False(t, isErr, text)
	assert.NotContains(t, text, "Approval Tx")
	assert.Equal(t, int32(2), posted.Load())

	for _, bad := range []map[string]any{{"price": "0"}, {"price": "-1"}, {"token_id": "x"}, {"expiration_hours": 9000},
		{"contract_address": "0xBC4CA0EDA7647A8AB7C2061C2E118A18A936F13d"}} {
		args := maps.Clone(in)
		maps.Copy(args, bad)
		text, isErr = run(t, ctx, createListing, args)
		assert.True(t, isErr, text)
	}
	assert.Equal(t, int32(2), posted.Load())
}

func TestUpdateListing(t *testing.T) {
	chain := useChain(t, newEnv(t))
	oldHash := "0x" + strings.Repeat("cd", 32)
	var posted, cancelled atomic.Int32
	listing := listingHandler(t, &posted, chain.Addr)
	serve(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/cancel") {
			assert.Equal(t, "/orders/chain/base/protocol/"+seaport.Hex()+"/"+oldHash+"/cancel", r.URL.Path)
			var body struct {
				OffererSignature string `json:"offererSignature"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.True(t, recovers(t, cancelTypedData(1337, seaport, common.HexToHash(oldHash)), body.OffererSignature, chain.Addr))
			cancelled.Add(1)
			_, _ = w.Write([]byte(`{"last_signature_issued_valid_until":null}`))
			return
		}
		listing(w, r)
	})
	ctx := chain.Context()
	in := map[string]any{"wallet_address": chain.Addr.Hex(), "order_hash": oldHash,
		"protocol_address": strings.ToLower(seaport.Hex()), "contract_address": nftAddr.Hex(), "token_id": "1234",
		"new_price": "1.0", "expiration_hours": 24}

	// A bad price fails before anything is cancelled.
	in["new_price"] = "abc"
	text, isErr := run(t, ctx, updateListing, in)
	assert.True(t, isErr, text)
	assert.Zero(t, cancelled.Load())

	in["new_price"] = "1.0"
	text, isErr = run(t, ctx, updateListing, in)
	require.False(t, isErr, text)
	assert.Equal(t, "**Listing Updated on OpenSea**\nOld Order: "+oldHash+" (cancelled)\nContract: "+nftAddr.Hex()+
		"\nToken ID: 1234\nNew Price: 1.0 ETH\nChain: base\nNew Order Hash: 0xfeed\n", text)
	assert.Equal(t, int32(1), cancelled.Load())
	assert.Equal(t, int32(1), posted.Load())
}

func TestCancelListing(t *testing.T) {
	hash := "0x" + strings.Repeat("ef", 32)
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/orders/chain/matic/protocol/"+seaport.Hex()+"/"+hash+"/cancel", r.URL.Path)
		body, _ := io.ReadAll(r.Body)
		assert.Empty(t, body)
		_, _ = w.Write([]byte(`{}`))
	})
	ctx := tooltest.Context(env)
	text, isErr := run(t, ctx, cancelListing, map[string]any{"order_hash": hash, "protocol_address": seaport.Hex(), "chain": "matic"})
	require.False(t, isErr, text)
	assert.Equal(t, "**Listing Cancelled on OpenSea**\nOrder Hash: "+hash+"\nChain: matic", text)

	text, isErr = run(t, ctx, cancelListing, map[string]any{"order_hash": "0x12/../x", "protocol_address": seaport.Hex(), "chain": "matic"})
	assert.True(t, isErr)
	assert.Contains(t, text, "invalid order_hash")
}

func TestBuyNFT(t *testing.T) {
	chain := useChain(t, newEnv(t))
	hash := "0x" + strings.Repeat("12", 32)
	serve(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/listings/fulfillment_data", r.URL.Path)
		var body map[string]map[string]string
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, map[string]string{"hash": hash, "chain": "base", "protocol_address": seaport.Hex()}, body["listing"])
		assert.Equal(t, chain.Addr.Hex(), body["fulfiller"]["address"])
		_, _ = w.Write([]byte(`{"protocol":"seaport1.6","fulfillment_data":{"transaction":{
			"function":"` + basicOrderFunction + `","chain":1337,"to":"` + strings.ToLower(seaport.Hex()) + `",
			"value":1000000000000000,"input_data":` + basicOrderInput + `},"orders":[]}}`))
	})
	text, isErr := run(t, chain.Context(), buyNFT, map[string]any{
		"wallet_address": chain.Addr.Hex(), "order_hash": hash, "protocol_address": seaport.Hex()})
	require.False(t, isErr, text)
	assert.True(t, strings.HasPrefix(text, "**NFT Purchased on OpenSea**\nOrder Hash: "+hash+"\nTx: 0x"), text)
	assert.True(t, strings.HasSuffix(text, "\nChain: base"), text)

	assert.Equal(t, "1000000000000000", chain.Balance(t, seaport).String(), "the price is sent with the call")
}

func TestGuestCannotTrade(t *testing.T) {
	env := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("no request for guests") })
	team := "team1"
	guest := tool.WithScope(context.Background(), &tool.Scope{Agent: &models.Agent{ID: "agent1", TeamID: &team},
		TeamID: "team9", Env: env})
	text, isErr := run(t, guest, buyNFT, map[string]any{"wallet_address": vectorAddr,
		"order_hash": "0x" + strings.Repeat("12", 32), "protocol_address": seaport.Hex()})
	assert.True(t, isErr)
	assert.Contains(t, text, "Signing is not allowed")
}
