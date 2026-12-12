package x402

import (
	"cmp"
	"context"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// order is a row of x402_orders: one payment an agent made through x402.
// Only this toolset reads and writes the table.
type order struct {
	ID          string `gorm:"primaryKey"`
	AgentID     string
	ChatID      string
	UserID      *string
	TaskID      *string
	ToolName    string
	Method      string
	URL         string `gorm:"column:url"`
	MaxValue    *int64
	Amount      int64
	Asset       string
	Network     string
	PayTo       string
	Payer       *string
	TxHash      *string
	Status      string
	Error       *string
	HTTPStatus  *int `gorm:"column:http_status"`
	Description *string
	CreatedAt   time.Time
}

// TableName implements gorm's Tabler.
func (order) TableName() string { return "x402_orders" }

const statusSuccess = "success"

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// recordOrder stores the payment of a successful paid response from its
// decoded settlement header. Responses without one were not paid and are
// skipped; a failure to record never fails the tool.
func (p *payment) recordOrder(ctx context.Context, resp *http.Response, settled map[string]any) {
	s := tool.ScopeFrom(ctx)
	if s.Env.DB == nil {
		return
	}
	if settled == nil {
		p.log.Debug("no x402 payment response header, order not recorded")
		return
	}
	amount := firstStr(settled, "amount")
	asset := firstStr(settled, "asset")
	network := firstStr(settled, "network")
	payTo := firstStr(settled, "payTo", "pay_to")
	description := firstStr(settled, "description")
	accepted, _ := settled["accepted"].(map[string]any) // nil map reads are empty
	amount = cmp.Or(amount, firstStr(accepted, "amount", "maxAmountRequired"))
	asset = cmp.Or(asset, firstStr(accepted, "asset"))
	network = cmp.Or(network, firstStr(accepted, "network"))
	payTo = cmp.Or(payTo, firstStr(accepted, "payTo", "pay_to"))
	if r := p.selected; r != nil {
		amount, asset = cmp.Or(amount, r.GetAmount()), cmp.Or(asset, r.GetAsset())
		network, payTo = cmp.Or(network, r.GetNetwork()), cmp.Or(payTo, r.GetPayTo())
	}
	description = cmp.Or(description, p.description)

	var units int64 // 0 when the amount is missing or not an integer
	if v, ok := new(big.Int).SetString(amount, 10); ok {
		if !v.IsInt64() {
			p.log.Warn("x402 payment amount does not fit an order", zap.String("amount", amount))
			return
		}
		units = v.Int64()
	}
	status := statusSuccess
	if ok, isBool := settled["success"].(bool); isBool && !ok {
		status = "failed"
	}
	o := order{
		ID: models.NewID(), AgentID: s.Agent.ID, ChatID: s.ChatID, UserID: optional(s.UserID),
		ToolName: p.toolName, Method: p.args.method(), URL: p.args.URL, MaxValue: p.maxValue, Amount: units,
		Asset: cmp.Or(asset, "unknown"), Network: cmp.Or(normalizeNetwork(network), "unknown"), PayTo: cmp.Or(payTo, "unknown"),
		Payer: optional(p.w.SignerAddress().Hex()), TxHash: optional(firstStr(settled, "transaction", "txHash")),
		Status: status, Error: optional(firstStr(settled, "errorReason")), HTTPStatus: &resp.StatusCode,
		Description: optional(description), CreatedAt: time.Now().UTC(),
	}
	if task, ok := strings.CutPrefix(s.ChatID, models.AutonomousChatPrefix); ok {
		o.TaskID = &task
	}
	// The run may be ending; the order must still be stored.
	if err := s.Env.DB.WithContext(context.WithoutCancel(ctx)).Create(&o).Error; err != nil {
		p.log.Error("failed to record x402 order", zap.Error(err))
	}
}

// listOrders returns an agent's latest successful orders, newest first.
func listOrders(ctx context.Context, db *gorm.DB, agentID string, limit int) ([]order, error) {
	var rows []order
	err := db.WithContext(ctx).Where("agent_id = ? AND status = ?", agentID, statusSuccess).
		Order("created_at DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// assetDecimals are the decimals of the assets orders name by symbol.
var assetDecimals = map[string]uint8{"USDC": 6, "USDT": 6, "DAI": 18, "WETH": 18, "ETH": 18}

// usdcAddresses are the USDC tokens of the wallet networks.
var usdcAddresses = func() map[common.Address]bool {
	m := map[common.Address]bool{}
	for _, n := range wallets.Networks() {
		m[n.USDC] = true
	}
	return m
}()

// assetLabel returns the display name and decimals of an order asset: a
// symbol, or a token address (USDC addresses of the wallet networks are
// recognized). Unknown assets default to 6 decimals, like USDC.
func assetLabel(asset string) (string, uint8) {
	if d, ok := assetDecimals[strings.ToUpper(asset)]; ok {
		return asset, d
	}
	if common.IsHexAddress(asset) && usdcAddresses[common.HexToAddress(asset)] {
		return "USDC", 6
	}
	return asset, 6
}

// formatOrderAmount renders base units in whole units of the asset.
func formatOrderAmount(units int64, asset string) string {
	label, decimals := assetLabel(asset)
	return wallets.FormatUnits(big.NewInt(units), decimals) + " " + label
}

func formatOrders(rows []order) string {
	if len(rows) == 0 {
		return "No successful x402 payment orders found for this agent."
	}
	parts := []string{fmt.Sprintf("Recent x402 Orders (%d):", len(rows))}
	for i, o := range rows {
		parts = append(parts, fmt.Sprintf("\n[%d] %s", i+1, o.CreatedAt.UTC().Format("2006-01-02 15:04:05 UTC")),
			"    URL: "+o.URL)
		if o.Description != nil && *o.Description != "" {
			parts = append(parts, "    Description: "+*o.Description)
		}
		parts = append(parts, "    Amount: "+formatOrderAmount(o.Amount, o.Asset))
		if o.TxHash != nil && *o.TxHash != "" {
			parts = append(parts, "    TxHash: "+*o.TxHash)
		}
	}
	return strings.Join(parts, "\n")
}
