// Package allora fetches ETH/BTC price predictions from the Allora network
// through the Upshot API.
package allora

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed allora.jpeg
var icon []byte

// baseURL is the Allora API root; a variable so tests can point it at a fake.
var baseURL = "https://api.upshot.xyz/v2/allora"

func init() {
	tool.Register(&tool.Toolset{
		Name:  "allora",
		Title: "Allora",
		Description: "Integration with Allora API for blockchain-based price predictions and market " +
			"forecasting services via Upshot's prediction markets",
		Tags:      []string{"Analytics", "Crypto"},
		Web3:      true,
		Icon:      "allora.jpeg",
		IconData:  icon,
		Available: func(env *tool.Env) bool { return env.Config.Tools.Allora != "" },
		Tools:     []*tool.Tool{getPrice},
	})
}

type priceInput struct {
	Token     string `json:"token" description:"ETH or BTC" enum:"ETH,BTC"`
	TimeFrame string `json:"time_frame" description:"5m or 8h" enum:"5m,8h"`
}

// prediction keeps the fields of the Allora response the model needs.
type prediction struct {
	Data struct {
		TokenDecimals int `json:"token_decimals"`
		InferenceData struct {
			NetworkInference                        string   `json:"network_inference"`
			NetworkInferenceNormalized              string   `json:"network_inference_normalized"`
			ConfidenceIntervalPercentiles           []string `json:"confidence_interval_percentiles"`
			ConfidenceIntervalPercentilesNormalized []string `json:"confidence_interval_percentiles_normalized"`
			ConfidenceIntervalValues                []string `json:"confidence_interval_values"`
			ConfidenceIntervalValuesNormalized      []string `json:"confidence_interval_values_normalized"`
		} `json:"inference_data"`
	} `json:"data"`
}

var getPrice = tool.New(tool.Spec{
	Name:        "allora_get_price_prediction",
	Title:       "Get Price Prediction",
	Description: "Get ETH or BTC price prediction from Allora (5-minute or 8-hour).",
	Price:       decimal.NewFromInt(230),
	Parallel:    true,
}, func(ctx context.Context, in priceInput) (tool.Result, error) {
	token := strings.ToUpper(strings.TrimSpace(in.Token))
	frame := strings.ToLower(strings.TrimSpace(in.TimeFrame))
	if token != "ETH" && token != "BTC" {
		return tool.Result{}, fmt.Errorf("unsupported token %q: use ETH or BTC", in.Token)
	}
	if frame != "5m" && frame != "8h" {
		return tool.Result{}, fmt.Errorf("unsupported time_frame %q: use 5m or 8h", in.TimeFrame)
	}
	var out prediction
	err := tool.DoJSON(ctx, tool.Request{
		URL:     baseURL + "/consumer/price/ethereum-11155111/" + token + "/" + frame,
		Headers: map[string]string{"x-api-key": tool.ScopeFrom(ctx).Env.Config.Tools.Allora},
	}, &out)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error from Allora API: %w", err)
	}
	return tool.JSON(out)
})
