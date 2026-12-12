package allora

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

const fixture = `{"request_id":"r","status":true,"data":{"signature":"sig","token_decimals":18,
 "inference_data":{"network_inference":"3000","network_inference_normalized":"3000.5",
  "confidence_interval_percentiles":["2.28","97.72"],"confidence_interval_percentiles_normalized":["2.28","97.72"],
  "confidence_interval_values":["2900","3100"],"confidence_interval_values_normalized":["2900.1","3100.2"],
  "topic_id":"1","timestamp":1,"extra_data":""}}}`

func setup(t *testing.T, h http.HandlerFunc) *tool.Env {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old })
	env := tooltest.Env(t)
	env.Config.Tools.Allora = "k"
	return env
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("allora")
	require.True(t, ok)
	require.Len(t, ts.Tools, 1)
	assert.Equal(t, "allora_get_price_prediction", ts.Tools[0].Name)
	assert.Equal(t, "230", ts.Tools[0].Price.String())
	assert.NotEmpty(t, ts.IconData)
	assert.False(t, ts.IsAvailable(tooltest.Env(t)))
}

func TestGetPrice(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/consumer/price/ethereum-11155111/ETH/8h", r.URL.Path)
		assert.Equal(t, "k", r.Header.Get("x-api-key"))
		_, _ = w.Write([]byte(fixture))
	})
	text, isErr, err := tooltest.Call(tooltest.Context(env), getPrice, map[string]any{"token": "eth", "time_frame": "8h"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	var out prediction
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Equal(t, 18, out.Data.TokenDecimals)
	assert.Equal(t, "3000.5", out.Data.InferenceData.NetworkInferenceNormalized)
	assert.NotContains(t, text, "signature")
}

func TestGetPriceErrors(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	ctx := tooltest.Context(env)
	text, isErr, err := tooltest.Call(ctx, getPrice, map[string]any{"token": "SOL", "time_frame": "5m"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "unsupported token")

	text, isErr, err = tooltest.Call(ctx, getPrice, map[string]any{"token": "BTC", "time_frame": "5m"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "error from Allora API")
}
