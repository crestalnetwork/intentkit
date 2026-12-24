// Package mcprecta exposes Recta Preflight's hosted MCP server as a toolset.
// Before a cross-chain USDC/USDT transfer, the agent gets the estimated cost
// and arrival time of its route and whether Recta can show a cheaper route
// for that transfer. The tools are whatever the server lists at run time,
// named mcp_recta_<tool>. No API key. Terms, limits and availability:
// https://api.recta.build/preflight; data handling:
// https://api.recta.build/privacy.
package mcprecta

import (
	_ "embed"

	"github.com/crestalnetwork/intentkit/server/mcp"
	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed recta.png
var icon []byte

// server is the Recta Preflight MCP server; tests point URL at a fake.
var server = &mcp.Server{
	Toolset: tool.Toolset{
		Name:        "mcp_recta",
		Title:       "Recta Preflight",
		Description: "Estimates the total cost and arrival time of a cross-chain USDC/USDT transfer and says whether Recta can show a cheaper route for it. Terms and limits: https://api.recta.build/preflight. Data: https://api.recta.build/privacy",
		Tags:        []string{"DeFi", "Crypto"},
		Web3:        true,
		Icon:        "recta.png",
		IconData:    icon,
	},
	URL:       "https://api.recta.build/preflight/mcp",
	Transport: mcp.StreamableHTTP,
	// No API key. Read-only tools run in parallel (the server marks them).
}

func init() {
	mcp.Register(server)
}
