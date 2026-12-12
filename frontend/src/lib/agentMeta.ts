import type { Agent } from "@/types/agent";

// Only agents owned by the local system can be edited here.
export function canEditAgent(agent: Pick<Agent, "owner"> | undefined) {
  return !!agent && (!agent.owner || agent.owner === "system");
}

// One line summarising the agent's model and capabilities for the header;
// the toolset names (see useToolsetTitles) go in the tooltip.
export function agentMetaLine(
  agent: Pick<Agent, "model" | "search_internet">,
  toolsets: string[],
) {
  const parts = [agent.model];
  if (toolsets.length > 0) {
    parts.push(`${toolsets.length} toolset${toolsets.length === 1 ? "" : "s"}`);
  }
  if (agent.search_internet) parts.push("web search");
  return {
    text: parts.join(" · "),
    title:
      toolsets.length > 0
        ? `Model: ${agent.model}\nToolsets: ${toolsets.join(", ")}`
        : `Model: ${agent.model}`,
  };
}
