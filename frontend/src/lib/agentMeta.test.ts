import { describe, expect, it } from "vitest";

import { agentMetaLine } from "./agentMeta";

describe("agentMetaLine", () => {
  it("summarises model, toolset count and web search", () => {
    const meta = agentMetaLine({ model: "gemini-flash", search_internet: true }, [
      "Image Generation",
      "DeFiLlama",
    ]);
    expect(meta.text).toBe("gemini-flash · 2 toolsets · web search");
    expect(meta.title).toBe("Model: gemini-flash\nToolsets: Image Generation, DeFiLlama");
  });

  it("uses the singular and omits empty parts", () => {
    expect(agentMetaLine({ model: "m", search_internet: false }, ["A"]).text).toBe(
      "m · 1 toolset",
    );
    expect(agentMetaLine({ model: "m", search_internet: null }, [])).toEqual({
      text: "m",
      title: "Model: m",
    });
  });
});
