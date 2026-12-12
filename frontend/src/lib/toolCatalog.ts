// Types and helpers for the toolset catalog served by GET /metadata/tools.

import type { Agent } from "@/types/agent";

export interface ToolInfo {
  title?: string;
  description?: string;
}

export interface ToolsetCatalogEntry {
  title?: string;
  description?: string;
  "x-icon"?: string;
  "x-web3"?: boolean;
  tools?: Record<string, ToolInfo>;
}

export type ToolCatalog = Record<string, ToolsetCatalogEntry>;

export type ToolsetSelection = Partial<Pick<Agent, "toolsets" | "tools">>;

const ownerCache = new WeakMap<ToolCatalog, Map<string, string>>();

// tool name -> toolset name, built once per catalog object.
function toolOwners(catalog: ToolCatalog): Map<string, string> {
  let owners = ownerCache.get(catalog);
  if (!owners) {
    owners = new Map();
    for (const [key, toolset] of Object.entries(catalog)) {
      for (const tool of Object.keys(toolset.tools ?? {})) {
        owners.set(tool, key);
      }
    }
    ownerCache.set(catalog, owners);
  }
  return owners;
}

// The agent's enabled toolset names. Stored `toolsets` are kept as they are:
// the catalog leaves out toolsets this deployment cannot run right now, and
// dropping those would disable them on the next save. Agents without
// `toolsets` get every catalog toolset owning one of their legacy `tools` (or
// named by one, as remote MCP servers were stored), so nothing is lost.
export function enabledToolsets(
  catalog: ToolCatalog,
  agent: ToolsetSelection,
): string[] {
  if (agent.toolsets) return [...new Set(agent.toolsets)];
  const owners = toolOwners(catalog);
  const names = new Set((agent.tools ?? []).map((tool) => owners.get(tool) ?? tool));
  return Object.keys(catalog).filter((key) => names.has(key));
}

// Human-readable names of the agent's enabled toolsets the catalog lists, in
// catalog order.
export function toolsetTitles(catalog: ToolCatalog, agent: ToolsetSelection): string[] {
  const enabled = new Set(enabledToolsets(catalog, agent));
  return Object.keys(catalog)
    .filter((key) => enabled.has(key))
    .map((key) => catalog[key].title || key);
}
