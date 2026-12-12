package x402

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// priceOffer is one payment option of a 402 response, with the fields of
// both protocol versions.
type priceOffer struct {
	Scheme            string         `json:"scheme"`
	Network           string         `json:"network"`
	Asset             string         `json:"asset"`
	Amount            any            `json:"amount"`            // v2
	MaxAmountRequired any            `json:"maxAmountRequired"` // v1
	PayTo             string         `json:"payTo"`
	Description       string         `json:"description"` // v1
	MaxTimeoutSeconds any            `json:"maxTimeoutSeconds"`
	Extra             map[string]any `json:"extra"`
	OutputSchema      any            `json:"outputSchema"` // v1
}

// priceInfo is a 402 Payment Required challenge.
type priceInfo struct {
	Resource   json.RawMessage `json:"resource"` // v2: {url, description, mimeType}
	Accepts    []priceOffer    `json:"accepts"`
	Extensions map[string]any  `json:"extensions"`
}

// parsePaymentRequired reads the challenge of a 402 response: the v2
// PAYMENT-REQUIRED header, else the v1 JSON body.
func parsePaymentRequired(h http.Header, body string) (*priceInfo, error) {
	raw := []byte(body)
	if v := h.Get("Payment-Required"); v != "" {
		if raw = headerBytes(v); raw == nil {
			return nil, errors.New("failed to decode payment required header")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var info priceInfo
	if err := dec.Decode(&info); err != nil {
		return nil, fmt.Errorf("failed to parse payment requirements: %w", err)
	}
	return &info, nil
}

// formatPrice renders a challenge for the model.
func formatPrice(info *priceInfo) string {
	lines := []string{"Payment Required:"}
	if bazaar, ok := info.Extensions["bazaar"].(map[string]any); ok {
		if bi, ok := bazaar["info"].(map[string]any); ok {
			if v, ok := bi["input"]; ok && v != nil {
				lines = append(lines, "  Bazaar Input Example: "+indentJSON(v, "  "))
			}
			if v, ok := bi["output"]; ok && v != nil {
				lines = append(lines, "  Bazaar Output Example: "+indentJSON(v, "  "))
			}
		}
		if v, ok := bazaar["schema"]; ok && v != nil {
			lines = append(lines, "  Bazaar Schema: "+indentJSON(v, "  "))
		}
	}
	var resource struct {
		Description string `json:"description"`
	}
	_ = json.Unmarshal(info.Resource, &resource) // v1 has no resource object
	for _, o := range info.Accepts {
		lines = append(lines,
			"  - Amount: "+cmp.Or(str(o.Amount), str(o.MaxAmountRequired), "unknown"),
			"    Asset: "+cmp.Or(o.Asset, "unknown"),
			"    Network: "+cmp.Or(o.Network, "unknown"),
			"    Scheme: "+cmp.Or(o.Scheme, "unknown"),
			"    Pay To: "+cmp.Or(o.PayTo, "unknown"),
			"    Description: "+cmp.Or(o.Description, resource.Description, "unknown"),
			"    Max Timeout: "+cmp.Or(str(o.MaxTimeoutSeconds), "unknown")+"s",
		)
		if schema := o.Extra["input_schema"]; schema != nil {
			lines = append(lines, "    Input Schema: "+indentJSON(schema, "    "))
		} else if schema := o.Extra["inputSchema"]; schema != nil {
			lines = append(lines, "    Input Schema: "+indentJSON(schema, "    "))
		}
		if o.OutputSchema != nil {
			lines = append(lines, "    Output Schema: "+indentJSON(o.OutputSchema, "    "))
		}
	}
	return strings.Join(lines, "\n")
}

// indentJSON renders v as indented JSON continuing at prefix.
func indentJSON(v any, prefix string) string {
	b, err := json.MarshalIndent(v, prefix, "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
