package opensea

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"

	"github.com/crestalnetwork/intentkit/server/wallets"
)

// Seaport and OpenSea deployment constants (identical on every chain).
var (
	// seaport is Seaport 1.6: it verifies listing signatures, keeps the
	// offerer counters and is the protocol_address of OpenSea orders.
	seaport = common.HexToAddress("0x0000000000000068F116a894984e2DB1123eB395")
	// conduit moves listed NFTs; it is the address behind conduitKey.
	conduit    = common.HexToAddress("0x1E0049783F008A0085193E00003D00cd54003c71")
	conduitKey = common.HexToHash("0x0000007b02230091a7ed01230072f7006a004d60a8d4e71d599b8104250f0000")
	// zone is OpenSea's SignedZone, which restricted listings must name.
	zone         = common.HexToAddress("0x000056F7000000EcE9003ca63978907a00FFD100")
	feeRecipient = common.HexToAddress("0x0000a26b00c1F0DF003000390027140000fAa719")
)

const (
	// feeBPS is OpenSea's marketplace fee (2.5%).
	feeBPS                  = 250
	orderTypeFullRestricted = 2
	itemTypeNative          = 0
	itemTypeERC721          = 2
	maxExpirationHours      = 8760
	defaultExpirationHours  = 168
)

// openSeaChains maps wallet networks to OpenSea chain names.
var openSeaChains = []struct{ network, chain string }{
	{"ethereum-mainnet", "ethereum"},
	{"polygon-mainnet", "matic"},
	{"arbitrum-mainnet", "arbitrum"},
	{"optimism-mainnet", "optimism"},
	{"base-mainnet", "base"},
	{"bnb-mainnet", "bsc"},
}

// chainOf returns the OpenSea chain of a wallet network.
func chainOf(n *wallets.Network) (string, error) {
	ids := make([]string, len(openSeaChains))
	for i, c := range openSeaChains {
		if c.network == n.ID {
			return c.chain, nil
		}
		ids[i] = c.network
	}
	return "", fmt.Errorf("network %s is not supported by OpenSea. Supported: %s", n.ID, strings.Join(ids, ", "))
}

// ABI fragments of Seaport's structs.
const (
	offerItemABI = `{"name":"itemType","type":"uint8"},{"name":"token","type":"address"},` +
		`{"name":"identifierOrCriteria","type":"uint256"},{"name":"startAmount","type":"uint256"},{"name":"endAmount","type":"uint256"}`
	orderParametersABI = `{"name":"parameters","type":"tuple","components":[` +
		`{"name":"offerer","type":"address"},{"name":"zone","type":"address"},` +
		`{"name":"offer","type":"tuple[]","components":[` + offerItemABI + `]},` +
		`{"name":"consideration","type":"tuple[]","components":[` + offerItemABI + `,{"name":"recipient","type":"address"}]},` +
		`{"name":"orderType","type":"uint8"},{"name":"startTime","type":"uint256"},{"name":"endTime","type":"uint256"},` +
		`{"name":"zoneHash","type":"bytes32"},{"name":"salt","type":"uint256"},{"name":"conduitKey","type":"bytes32"},` +
		`{"name":"totalOriginalConsiderationItems","type":"uint256"}]}`
	basicOrderParametersABI = `{"name":"parameters","type":"tuple","components":[` +
		`{"name":"considerationToken","type":"address"},{"name":"considerationIdentifier","type":"uint256"},` +
		`{"name":"considerationAmount","type":"uint256"},{"name":"offerer","type":"address"},{"name":"zone","type":"address"},` +
		`{"name":"offerToken","type":"address"},{"name":"offerIdentifier","type":"uint256"},{"name":"offerAmount","type":"uint256"},` +
		`{"name":"basicOrderType","type":"uint8"},{"name":"startTime","type":"uint256"},{"name":"endTime","type":"uint256"},` +
		`{"name":"zoneHash","type":"bytes32"},{"name":"salt","type":"uint256"},{"name":"offererConduitKey","type":"bytes32"},` +
		`{"name":"fulfillerConduitKey","type":"bytes32"},{"name":"totalOriginalAdditionalRecipients","type":"uint256"},` +
		`{"name":"additionalRecipients","type":"tuple[]","components":[{"name":"amount","type":"uint256"},{"name":"recipient","type":"address"}]},` +
		`{"name":"signature","type":"bytes"}]}`
	fulfilledABI = `"outputs":[{"name":"fulfilled","type":"bool"}],"stateMutability":"payable"`
)

// seaportABI holds getCounter and the fulfillment functions OpenSea's
// fulfillment data may name.
var seaportABI = wallets.MustABI(`[
{"type":"function","name":"getCounter","stateMutability":"view","inputs":[{"name":"offerer","type":"address"}],"outputs":[{"name":"counter","type":"uint256"}]},
{"type":"function","name":"fulfillBasicOrder","inputs":[` + basicOrderParametersABI + `],` + fulfilledABI + `},
{"type":"function","name":"fulfillBasicOrder_efficient_6GL6yc","inputs":[` + basicOrderParametersABI + `],` + fulfilledABI + `},
{"type":"function","name":"fulfillOrder","inputs":[{"name":"order","type":"tuple","components":[` + orderParametersABI +
	`,{"name":"signature","type":"bytes"}]},{"name":"fulfillerConduitKey","type":"bytes32"}],` + fulfilledABI + `},
{"type":"function","name":"fulfillAdvancedOrder","inputs":[{"name":"advancedOrder","type":"tuple","components":[` + orderParametersABI +
	`,{"name":"numerator","type":"uint120"},{"name":"denominator","type":"uint120"},{"name":"signature","type":"bytes"},{"name":"extraData","type":"bytes"}]},` +
	`{"name":"criteriaResolvers","type":"tuple[]","components":[{"name":"orderIndex","type":"uint256"},{"name":"side","type":"uint8"},` +
	`{"name":"index","type":"uint256"},{"name":"identifier","type":"uint256"},{"name":"criteriaProof","type":"bytes32[]"}]},` +
	`{"name":"fulfillerConduitKey","type":"bytes32"},{"name":"recipient","type":"address"}],` + fulfilledABI + `}
]`)

// erc721ABI holds the operator approval functions.
var erc721ABI = wallets.MustABI(`[
{"type":"function","name":"isApprovedForAll","stateMutability":"view","inputs":[{"name":"owner","type":"address"},{"name":"operator","type":"address"}],"outputs":[{"name":"","type":"bool"}]},
{"type":"function","name":"setApprovalForAll","stateMutability":"nonpayable","inputs":[{"name":"operator","type":"address"},{"name":"approved","type":"bool"}],"outputs":[]}
]`)

// orderItem is an offer or consideration item as OpenSea's API takes it
// (uint256 values as decimal strings).
type orderItem struct {
	ItemType             int    `json:"itemType"`
	Token                string `json:"token"`
	IdentifierOrCriteria string `json:"identifierOrCriteria"`
	StartAmount          string `json:"startAmount"`
	EndAmount            string `json:"endAmount"`
	Recipient            string `json:"recipient,omitempty"`
}

// orderComponents is a Seaport order as signed and posted to OpenSea.
type orderComponents struct {
	Offerer                         string      `json:"offerer"`
	Zone                            string      `json:"zone"`
	Offer                           []orderItem `json:"offer"`
	Consideration                   []orderItem `json:"consideration"`
	OrderType                       int         `json:"orderType"`
	StartTime                       string      `json:"startTime"`
	EndTime                         string      `json:"endTime"`
	ZoneHash                        string      `json:"zoneHash"`
	Salt                            string      `json:"salt"`
	ConduitKey                      string      `json:"conduitKey"`
	TotalOriginalConsiderationItems int         `json:"totalOriginalConsiderationItems"`
	Counter                         string      `json:"counter"`
}

// newListing builds the order selling an ERC-721 token for a.price wei of
// the native token, of which OpenSea's fee goes to its fee recipient.
func newListing(offerer common.Address, a listingArgs, counter, salt *big.Int, start time.Time) orderComponents {
	fee := new(big.Int).Div(new(big.Int).Mul(a.price, big.NewInt(feeBPS)), big.NewInt(10000))
	seller := new(big.Int).Sub(a.price, fee).String()
	zero := common.Address{}.Hex()
	return orderComponents{
		Offerer: offerer.Hex(),
		Zone:    zone.Hex(),
		Offer: []orderItem{{ItemType: itemTypeERC721, Token: a.nft.Hex(), IdentifierOrCriteria: a.tokenID.String(),
			StartAmount: "1", EndAmount: "1"}},
		Consideration: []orderItem{
			{ItemType: itemTypeNative, Token: zero, IdentifierOrCriteria: "0", StartAmount: seller, EndAmount: seller,
				Recipient: offerer.Hex()},
			{ItemType: itemTypeNative, Token: zero, IdentifierOrCriteria: "0", StartAmount: fee.String(), EndAmount: fee.String(),
				Recipient: feeRecipient.Hex()},
		},
		OrderType:                       orderTypeFullRestricted,
		StartTime:                       fmt.Sprint(start.Unix()),
		EndTime:                         fmt.Sprint(start.Unix() + int64(a.hours)*3600),
		ZoneHash:                        common.Hash{}.Hex(),
		Salt:                            salt.String(),
		ConduitKey:                      conduitKey.Hex(),
		TotalOriginalConsiderationItems: 2,
		Counter:                         counter.String(),
	}
}

// randomSalt returns a random uint256.
func randomSalt() (*big.Int, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	return new(big.Int).SetBytes(b[:]), nil
}

func seaportDomain(chainID int64, verifyingContract common.Address) apitypes.TypedDataDomain {
	return apitypes.TypedDataDomain{Name: "Seaport", Version: "1.6", ChainId: math.NewHexOrDecimal256(chainID),
		VerifyingContract: verifyingContract.Hex()}
}

var (
	offerItemType = []apitypes.Type{{Name: "itemType", Type: "uint8"}, {Name: "token", Type: "address"},
		{Name: "identifierOrCriteria", Type: "uint256"}, {Name: "startAmount", Type: "uint256"}, {Name: "endAmount", Type: "uint256"}}
	orderTypes = apitypes.Types{
		"OrderComponents": {{Name: "offerer", Type: "address"}, {Name: "zone", Type: "address"},
			{Name: "offer", Type: "OfferItem[]"}, {Name: "consideration", Type: "ConsiderationItem[]"},
			{Name: "orderType", Type: "uint8"}, {Name: "startTime", Type: "uint256"}, {Name: "endTime", Type: "uint256"},
			{Name: "zoneHash", Type: "bytes32"}, {Name: "salt", Type: "uint256"}, {Name: "conduitKey", Type: "bytes32"},
			{Name: "counter", Type: "uint256"}},
		"OfferItem":         offerItemType,
		"ConsiderationItem": append(offerItemType[:len(offerItemType):len(offerItemType)], apitypes.Type{Name: "recipient", Type: "address"}),
	}
)

// typedData is the EIP-712 message of the order on chainID.
func (o orderComponents) typedData(chainID int64) apitypes.TypedData {
	items := func(list []orderItem, withRecipient bool) []any {
		out := make([]any, len(list))
		for i, it := range list {
			m := map[string]any{"itemType": fmt.Sprint(it.ItemType), "token": it.Token,
				"identifierOrCriteria": it.IdentifierOrCriteria, "startAmount": it.StartAmount, "endAmount": it.EndAmount}
			if withRecipient {
				m["recipient"] = it.Recipient
			}
			out[i] = m
		}
		return out
	}
	return apitypes.TypedData{
		Types:       orderTypes,
		PrimaryType: "OrderComponents",
		Domain:      seaportDomain(chainID, seaport),
		Message: apitypes.TypedDataMessage{
			"offerer": o.Offerer, "zone": o.Zone,
			"offer": items(o.Offer, false), "consideration": items(o.Consideration, true),
			"orderType": fmt.Sprint(o.OrderType), "startTime": o.StartTime, "endTime": o.EndTime,
			"zoneHash": o.ZoneHash, "salt": o.Salt, "conduitKey": o.ConduitKey, "counter": o.Counter,
		},
	}
}

// cancelTypedData is the offerer's EIP-712 approval to cancel an order off
// chain: an OrderHash struct in the domain of the order's Seaport.
func cancelTypedData(chainID int64, protocol common.Address, orderHash common.Hash) apitypes.TypedData {
	return apitypes.TypedData{
		Types:       apitypes.Types{"OrderHash": {{Name: "orderHash", Type: "bytes32"}}},
		PrimaryType: "OrderHash",
		Domain:      seaportDomain(chainID, protocol),
		Message:     apitypes.TypedDataMessage{"orderHash": orderHash.Hex()},
	}
}

// fulfillmentTx is the transaction of OpenSea's fulfillment data.
// input_data holds either raw calldata ({"data": "0x..."}) or the decoded
// arguments of function, keyed by parameter name.
type fulfillmentTx struct {
	Function  string          `json:"function"`
	To        string          `json:"to"`
	Value     json.RawMessage `json:"value"`
	InputData json.RawMessage `json:"input_data"`
}

// calldata returns the transaction's calldata, encoding decoded arguments
// with the Seaport ABI. The function must match the ABI's signature
// exactly, so arguments are never packed for a different function.
func (t fulfillmentTx) calldata() ([]byte, error) {
	var raw struct {
		Data string `json:"data"`
	}
	if json.Unmarshal(t.InputData, &raw) == nil && raw.Data != "" {
		return hexutil.Decode(raw.Data)
	}
	name, _, _ := strings.Cut(t.Function, "(")
	m, ok := seaportABI.Methods[name]
	if !ok || name == "getCounter" || m.Sig != strings.ReplaceAll(t.Function, " ", "") {
		return nil, fmt.Errorf("unsupported fulfillment function %q", t.Function)
	}
	dec := json.NewDecoder(bytes.NewReader(t.InputData))
	dec.UseNumber()
	var args map[string]any
	if err := dec.Decode(&args); err != nil || args == nil {
		return nil, fmt.Errorf("invalid fulfillment input data: %w", err)
	}
	values := make([]any, len(m.Inputs))
	for i, in := range m.Inputs {
		v, ok := args[in.Name]
		if !ok {
			return nil, fmt.Errorf("fulfillment input data is missing %s", in.Name)
		}
		rv, err := abiValue(in.Type, v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", in.Name, err)
		}
		values[i] = rv.Interface()
	}
	packed, err := m.Inputs.Pack(values...)
	if err != nil {
		return nil, err
	}
	return append(append([]byte{}, m.ID...), packed...), nil
}

// abiValue converts a JSON value (decoded with UseNumber) to the Go value
// go-ethereum packs for t, covering the types of Seaport's fulfillment
// functions. Integers may be JSON numbers or decimal/hex strings; bytes are
// hex.
func abiValue(t abi.Type, v any) (reflect.Value, error) {
	switch t.T {
	case abi.AddressTy:
		s, _ := v.(string)
		if !common.IsHexAddress(s) {
			return reflect.Value{}, fmt.Errorf("invalid address %v", v)
		}
		return reflect.ValueOf(common.HexToAddress(s)), nil
	case abi.UintTy:
		n, err := bigValue(v)
		if err != nil {
			return reflect.Value{}, err
		}
		if n.Sign() < 0 || n.BitLen() > t.Size {
			return reflect.Value{}, fmt.Errorf("%s out of range for %s", n, t)
		}
		if t.Size > 64 {
			return reflect.ValueOf(n), nil
		}
		rv := reflect.New(t.GetType()).Elem()
		rv.SetUint(n.Uint64())
		return rv, nil
	case abi.BytesTy, abi.FixedBytesTy:
		s, _ := v.(string)
		b, err := hexutil.Decode(s)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("invalid bytes %v", v)
		}
		if t.T == abi.BytesTy {
			return reflect.ValueOf(b), nil
		}
		if len(b) != t.Size {
			return reflect.Value{}, fmt.Errorf("expected %d bytes, got %d", t.Size, len(b))
		}
		rv := reflect.New(t.GetType()).Elem()
		reflect.Copy(rv, reflect.ValueOf(b))
		return rv, nil
	case abi.SliceTy:
		list, ok := v.([]any)
		if !ok {
			return reflect.Value{}, fmt.Errorf("invalid array for %s", t)
		}
		rv := reflect.MakeSlice(t.GetType(), len(list), len(list))
		for i, item := range list {
			ev, err := abiValue(*t.Elem, item)
			if err != nil {
				return reflect.Value{}, err
			}
			rv.Index(i).Set(ev)
		}
		return rv, nil
	case abi.TupleTy:
		fields, ok := v.(map[string]any)
		if !ok {
			return reflect.Value{}, fmt.Errorf("invalid tuple for %s", t)
		}
		rv := reflect.New(t.GetType()).Elem()
		for i, name := range t.TupleRawNames {
			fv, ok := fields[name]
			if !ok {
				return reflect.Value{}, fmt.Errorf("missing field %s", name)
			}
			ev, err := abiValue(*t.TupleElems[i], fv)
			if err != nil {
				return reflect.Value{}, fmt.Errorf("%s: %w", name, err)
			}
			rv.Field(i).Set(ev)
		}
		return rv, nil
	}
	return reflect.Value{}, fmt.Errorf("unsupported ABI type %s", t)
}

// bigValue parses an integer from a JSON number or a decimal or 0x string.
func bigValue(v any) (*big.Int, error) {
	var s string
	switch x := v.(type) {
	case json.Number:
		s = x.String()
	case string:
		s = strings.TrimSpace(x)
	default:
		return nil, fmt.Errorf("invalid integer %v", v)
	}
	n, ok := math.ParseBig256(s)
	if !ok {
		// Large JSON numbers may come in exponent form (1e+21).
		f, _, err := new(big.Float).SetPrec(512).Parse(s, 10)
		if err != nil || !f.IsInt() {
			return nil, fmt.Errorf("invalid integer %q", s)
		}
		n, _ = f.Int(nil)
	}
	return n, nil
}

// quantity parses a JSON integer given as a number or a string; an absent
// value is zero.
func quantity(raw json.RawMessage) (*big.Int, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return new(big.Int), nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if v == nil {
		return new(big.Int), nil
	}
	return bigValue(v)
}
