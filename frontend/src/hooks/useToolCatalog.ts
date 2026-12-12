"use client";

import { useQuery } from "@tanstack/react-query";

import { metadataApi } from "@/lib/api";
import { toolsetTitles, type ToolCatalog, type ToolsetSelection } from "@/lib/toolCatalog";

// Toolset catalog from GET /metadata/tools; static per deploy, so cached long.
export function useToolCatalog() {
  return useQuery<ToolCatalog>({
    queryKey: ["tool-catalog"],
    queryFn: async () => (await metadataApi.getToolCatalog()) as ToolCatalog,
    staleTime: 60 * 60 * 1000,
    gcTime: Infinity,
  });
}

// Display names of the agent's enabled toolsets; empty until both load, so
// raw ids never flash.
export function useToolsetTitles(agent: ToolsetSelection | undefined): string[] {
  const { data: catalog } = useToolCatalog();
  return agent && catalog ? toolsetTitles(catalog, agent) : [];
}
