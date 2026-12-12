// Package mcpcoingecko exposes CoinGecko's hosted MCP server (crypto market
// data, prices, trends and analytics) as a toolset. The tools are whatever
// the server lists at run time, named mcp_coingecko_<tool>.
package mcpcoingecko

import (
	_ "embed"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/mcp"
	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed coingecko.svg
var icon []byte

// server is the CoinGecko MCP server; tests point URL at a fake.
var server = &mcp.Server{
	Toolset: tool.Toolset{
		Name:        "mcp_coingecko",
		Title:       "CoinGecko",
		Description: "Crypto market data, prices, trends, and analytics via CoinGecko API",
		Tags:        []string{"Crypto", "Market Data"},
		Web3:        true,
		Icon:        "coingecko.svg",
		IconData:    icon,
	},
	URL:       "https://mcp.api.coingecko.com/sse",
	Transport: mcp.SSE,
	APIKey:    func(cfg *config.Config) string { return cfg.Tools.CoinGecko },
	KeyHeader: "x-cg-demo-api-key",
	// Market data reads only.
	Spec: tool.Spec{Parallel: true},
}

func init() {
	mcp.Register(server)
}
