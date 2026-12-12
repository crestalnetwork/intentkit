import { describe, expect, it } from "vitest";

import { enabledToolsets, toolsetTitles, type ToolCatalog } from "./toolCatalog";

const catalog: ToolCatalog = {
  image: {
    title: "Image Generation",
    tools: { image_flux_pro: {}, image_gemini_flash: {} },
  },
  dexscreener: { tools: { dexscreener_search_token: {} } },
  video: { title: "Video Generation", tools: { video_hailuo: {} } },
  mcp_coingecko: { title: "CoinGecko", tools: {} },
};

describe("enabledToolsets", () => {
  it("keeps stored toolsets, including ones the catalog does not list", () => {
    // Unavailable here (e.g. no API key) but still valid server-side.
    expect(
      enabledToolsets(catalog, { toolsets: ["video", "dune", "video"], tools: null }),
    ).toEqual(["video", "dune"]);
  });

  it("derives toolsets from legacy tools when the agent has none", () => {
    // Any listed tool turns its whole toolset on; retired tools are ignored,
    // and a remote MCP server was stored under its toolset name.
    expect(
      enabledToolsets(catalog, {
        tools: ["image_gemini_flash", "github_search", "mcp_coingecko", "dexscreener_search_token"],
      }),
    ).toEqual(["image", "dexscreener", "mcp_coingecko"]);
    expect(enabledToolsets(catalog, { toolsets: null, tools: ["video_hailuo"] })).toEqual([
      "video",
    ]);
  });

  it("prefers an explicit empty toolset list over legacy tools", () => {
    expect(enabledToolsets(catalog, { toolsets: [], tools: ["image_flux_pro"] })).toEqual([]);
  });

  it("enables nothing when the agent has neither", () => {
    expect(enabledToolsets(catalog, { toolsets: null, tools: null })).toEqual([]);
  });
});

describe("toolsetTitles", () => {
  it("maps listed toolsets to their title in catalog order, falling back to the name", () => {
    expect(toolsetTitles(catalog, { toolsets: ["dexscreener", "dune", "image"] })).toEqual([
      "Image Generation",
      "dexscreener",
    ]);
  });

  it("falls back to legacy tools", () => {
    expect(toolsetTitles(catalog, { tools: ["image_flux_pro", "image_gemini_flash"] })).toEqual([
      "Image Generation",
    ]);
  });
});
