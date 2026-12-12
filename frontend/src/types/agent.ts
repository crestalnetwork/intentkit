/**
 * TypeScript types for Agent API responses
 */

export interface Agent {
  id: string;
  name: string | null;
  slug: string | null;
  picture: string | null;
  description: string | null;
  model: string;
  reasoning_effort: string | null;
  /** Enabled toolset names; absent or null on agents that predate toolsets. */
  toolsets?: string[] | null;
  /** Every tool of the enabled toolsets. Derived and read-only: set `toolsets`. */
  tools: string[] | null;
  skills?: string[] | null;
  version: string | null;
  statistics: Record<string, unknown> | null;
  assets: Record<string, unknown> | null;
  extra: Record<string, unknown> | null;
  search_internet: boolean | null;
  enable_activity: boolean | null;
  enable_post: boolean | null;
  public_info_updated_at: string | null;
  created_at: string;
  updated_at: string;

  // Ownership and visibility
  owner: string | null;
  team_id: string | null;
  visibility: number | null;

  // Flattened AgentResponse fields
  linked_telegram_username: string | null;
  linked_telegram_name: string | null;
  discord_username?: string | null; // Keeping as optional if needed by UI
}

export interface AgentQuota {
  // Deprecated, keeping for temporary compatibility if needed
  daily_quota: number;
  daily_used: number;
  monthly_quota: number;
  monthly_used: number;
}

export type AgentResponse = Agent;

// API Error response
export interface ApiError {
  key: string;
  message: string;
}
