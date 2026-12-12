package moralisapi

import (
	"encoding/json"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQuery(t *testing.T) {
	f, no := false, (*bool)(nil)
	zero := 0
	q := Query{}.
		Set("chain", "eth").
		Set("limit", 10).
		Set("flag", true).
		Set("liq", 1000.5).
		Set("list", []string{"a", "b"}).
		Opt("empty", "").
		Opt("zero", int64(0)).
		Opt("nilbool", no).
		Opt("falsebool", &f).
		Opt("zeroint", &zero).
		Opt("nolist", []string(nil))
	assert.Equal(t, url.Values{
		"chain": {"eth"}, "limit": {"10"}, "flag": {"true"}, "liq": {"1000.5"}, "list": {"a", "b"},
		"falsebool": {"false"}, "zeroint": {"0"},
	}, url.Values(q))
}

func TestLenientNumbers(t *testing.T) {
	var v struct {
		A Number  `json:"a"`
		B Number  `json:"b"`
		C Number  `json:"c"`
		D Number  `json:"d"`
		E Int     `json:"e"`
		F Int     `json:"f"`
		G *Number `json:"g"`
	}
	require.NoError(t, json.Unmarshal([]byte(`{"a":1.5,"b":"2.25","c":null,"d":"n/a","e":"1500000000","f":3,"g":null}`), &v))
	assert.InDelta(t, 1.5, float64(v.A), 1e-9)
	assert.InDelta(t, 2.25, float64(v.B), 1e-9)
	assert.Zero(t, v.C)
	assert.Zero(t, v.D)
	assert.EqualValues(t, 1500000000, v.E)
	assert.EqualValues(t, 3, v.F)
	assert.Nil(t, v.G)
	assert.Equal(t, 18, int(Or(v.G, 18)))
}

func TestPath(t *testing.T) {
	assert.Equal(t, "/wallets/0xabc/defi/positions", Path("wallets", "0xabc", "defi", "positions"))
	assert.Equal(t, "/wallets/..%2Fadmin%3Fx=1/stats", Path("wallets", "../admin?x=1", "stats"))
}
