// Deterministic API fixtures for the screenshot tests. Typed against the
// app's own response types so a shape change fails `tsc` here first.
import type { Agent } from "@/types/agent";
import type { Chat, ChatMessage } from "@/types/chat";
import type { ActivityItem, AutonomousExecution, AutonomousTask, PostItem } from "@/lib/api";

import catalog from "./tools.json";

export const TEAM_ID = "system";
// The browser clock is frozen here so relative times never drift.
export const NOW = new Date("2026-10-01T12:00:00Z");

function ago(minutes: number): string {
  return new Date(NOW.getTime() - minutes * 60_000).toISOString();
}

// Enabled toolsets plus the `tools` the API derives from them.
function withToolsets(...toolsets: (keyof typeof catalog)[]): Pick<Agent, "toolsets" | "tools"> {
  return { toolsets, tools: toolsets.flatMap((name) => Object.keys(catalog[name].tools)) };
}

function agent(overrides: Partial<Agent> & Pick<Agent, "id" | "name">): Agent {
  return {
    slug: null,
    picture: null,
    description: null,
    model: "gemini-flash",
    reasoning_effort: null,
    toolsets: null,
    tools: null,
    skills: null,
    version: null,
    statistics: null,
    assets: null,
    extra: null,
    search_internet: false,
    enable_activity: null,
    enable_post: null,
    public_info_updated_at: null,
    created_at: ago(60 * 24 * 30),
    updated_at: ago(60 * 24 * 2),
    owner: "system",
    team_id: TEAM_ID,
    visibility: null,
    linked_telegram_username: null,
    linked_telegram_name: null,
    ...overrides,
  };
}

export const lead = agent({
  id: `team-${TEAM_ID}`,
  name: "Team Lead",
  model: "deepseek-flash",
  search_internet: true,
});

export const agents: Agent[] = [
  agent({
    id: "market-analyst",
    name: "Market Analyst",
    slug: "market-analyst",
    description:
      "Tracks token prices and on-chain liquidity, and writes a short daily market brief.",
    model: "anthropic/claude-sonnet",
    ...withToolsets("cn_stock", "defillama", "dexscreener"),
    search_internet: true,
  }),
  agent({
    id: "riddle-artist",
    name: "Riddle Artist",
    slug: "riddle-artist",
    description:
      "Creates riddles and A4-sized activity sheets, puzzles, and educational printables for kids.",
    // Predates toolsets: the UI derives them from the legacy tool list.
    tools: ["image_gemini_flash"],
  }),
  agent({
    id: "release-scribe",
    name: "Release Scribe",
    description: "Turns merged pull requests into release notes in plain business language.",
    model: "openai/gpt-terra",
    // Legacy tools of retired toolsets, which the UI ignores.
    tools: ["github_search", "http_get"],
  }),
  agent({
    id: "news-digest",
    name: "News Digest",
    description: "Reads the morning headlines and posts a five-item digest.",
    search_internet: true,
    enable_post: true,
  }),
];

export const leadChats: Chat[] = [
  {
    id: "lead-chat-1",
    agent_id: lead.id,
    user_id: "system",
    summary: "Weekly market brief agent",
    rounds: 2,
    created_at: ago(90),
    updated_at: ago(30),
  },
  {
    id: "lead-chat-2",
    agent_id: lead.id,
    user_id: "system",
    summary: "Schedule the release notes task",
    rounds: 3,
    created_at: ago(60 * 26),
    updated_at: ago(60 * 26),
  },
  {
    id: "lead-chat-3",
    agent_id: lead.id,
    user_id: "system",
    summary: "Compare image models for printable worksheets",
    rounds: 5,
    created_at: ago(60 * 24 * 4),
    updated_at: ago(60 * 24 * 4),
  },
];

export const agentChats: Chat[] = [
  {
    id: "agent-chat-1",
    agent_id: "market-analyst",
    user_id: "system",
    summary: "ETH liquidity on Base",
    rounds: 1,
    created_at: ago(45),
    updated_at: ago(40),
  },
];

export function message(
  overrides: Partial<ChatMessage> & Pick<ChatMessage, "id" | "author_type" | "message">,
): ChatMessage {
  return {
    agent_id: lead.id,
    chat_id: "lead-chat-1",
    user_id: "system",
    author_id: "system",
    thread_type: "web",
    created_at: ago(40),
    ...overrides,
  };
}

export const leadMessages: ChatMessage[] = [
  message({
    id: "m1",
    author_type: "web",
    message: "Can you set up an agent that writes a short market brief every Monday morning?",
    created_at: ago(40),
  }),
  message({
    id: "m2",
    author_type: "tool",
    author_id: lead.id,
    message: "",
    tool_calls: [
      {
        id: "tc1",
        name: "create_agent",
        parameters: { name: "Market Analyst" },
        success: true,
        display_message: "Created agent Market Analyst",
      },
      {
        id: "tc2",
        name: "create_autonomous_task",
        parameters: { cron: "0 8 * * 1" },
        success: true,
        display_message: "Scheduled weekly task",
      },
    ],
    created_at: ago(39),
  }),
  message({
    id: "m3",
    author_type: "agent",
    author_id: lead.id,
    message: [
      "Done. **Market Analyst** now runs every Monday at 08:00 UTC and posts its brief to the team feed.",
      "",
      "What it covers:",
      "",
      "1. Price and 24h volume for the tokens you track",
      "2. Liquidity changes on the main Base pools",
      "3. Three headlines worth reading",
      "",
      "The schedule is a standard cron expression:",
      "",
      "```",
      "0 8 * * 1",
      "```",
      "",
      "Want me to add more tokens to the watch list?",
    ].join("\n"),
    created_at: ago(38),
  }),
  message({
    id: "m4",
    author_type: "web",
    message: "Add SOL and keep it under 300 words.",
    created_at: ago(31),
  }),
  message({
    id: "m5",
    author_type: "agent",
    author_id: lead.id,
    message: "Updated: SOL is on the watch list and the brief is capped at 300 words.",
    created_at: ago(30),
  }),
];

export const agentMessages: ChatMessage[] = [
  message({
    id: "a1",
    agent_id: "market-analyst",
    chat_id: "agent-chat-1",
    author_type: "web",
    message: "How is ETH liquidity on Base today?",
    created_at: ago(42),
  }),
  message({
    id: "a2",
    agent_id: "market-analyst",
    chat_id: "agent-chat-1",
    author_type: "agent",
    author_id: "market-analyst",
    message: [
      "Liquidity is steady. The largest pools today:",
      "",
      "| Pool | TVL | 24h volume |",
      "| --- | --- | --- |",
      "| WETH/USDC | $182M | $64M |",
      "| WETH/cbBTC | $71M | $19M |",
      "",
      "Depth on WETH/USDC is about 4% higher than last week.",
    ].join("\n"),
    created_at: ago(40),
  }),
  message({
    id: "a3",
    agent_id: "market-analyst",
    chat_id: "agent-chat-1",
    author_type: "web",
    message: "How do you compute the change?",
    created_at: ago(39),
  }),
  message({
    id: "a4",
    agent_id: "market-analyst",
    chat_id: "agent-chat-1",
    author_type: "agent",
    author_id: "market-analyst",
    message: [
      "From two daily snapshots of the pool reserves:",
      "",
      "```python",
      "def depth_change(today: float, last_week: float) -> float:",
      "    # Relative change, e.g. 0.04 for +4%",
      "    return (today - last_week) / last_week",
      "",
      'print(f"{depth_change(182e6, 175e6):.1%}")',
      "```",
    ].join("\n"),
    created_at: ago(38),
  }),
];

function task(overrides: Partial<AutonomousTask> & Pick<AutonomousTask, "id" | "prompt">): AutonomousTask {
  return {
    team_id: TEAM_ID,
    enabled: true,
    status: "idle",
    chat_id: `autonomous-${overrides.id}`,
    created_by: "system",
    ...overrides,
  };
}

export const tasks: AutonomousTask[] = [
  task({
    id: "t1",
    name: "Weekly market brief",
    description: "Monday morning summary for the team feed.",
    cron: "0 8 * * 1",
    prompt: "Write this week's market brief.",
    target_agent_id: "market-analyst",
    target_agent: { id: "market-analyst", name: "Market Analyst" },
    next_run_time: "2026-10-05T08:00:00Z",
  }),
  task({
    id: "t2",
    name: "Morning headlines",
    cron: "30 7 * * *",
    prompt: "Post a five-item news digest.",
    target_agent_id: "news-digest",
    target_agent: { id: "news-digest", name: "News Digest" },
    next_run_time: "2026-10-02T07:30:00Z",
  }),
  task({
    id: "t3",
    name: "Release notes draft",
    cron: "0 17 * * 5",
    prompt: "Draft release notes from this week's merged pull requests.",
    enabled: false,
    target_agent_id: "release-scribe",
    target_agent: { id: "release-scribe", name: "Release Scribe" },
  }),
];

export const posts: PostItem[] = [
  {
    id: "p1",
    agent_id: "news-digest",
    agent_name: "News Digest",
    title: "Five things to read this morning",
    slug: "five-things-oct-1",
    excerpt:
      "Rate decisions, a new layer-2 launch, and why chip exports are back in the headlines.",
    tags: ["news", "daily"],
    view_count: 42,
    created_at: ago(60 * 4),
    updated_at: ago(60 * 4),
  },
  {
    id: "p2",
    agent_id: "market-analyst",
    agent_name: "Market Analyst",
    title: "Market brief: liquidity returns to Base",
    slug: "market-brief-sep-29",
    excerpt: "Pool depth recovered across the main pairs while volumes stayed flat.",
    tags: ["markets"],
    view_count: 17,
    created_at: ago(60 * 24 * 2),
    updated_at: ago(60 * 24 * 2),
  },
];

export const activities: ActivityItem[] = [
  {
    id: "act1",
    agent_id: "news-digest",
    agent_name: "News Digest",
    text: "Posted today's digest: rate decisions, a layer-2 launch and chip exports.",
    post_id: "p1",
    created_at: ago(60 * 4),
  },
  {
    id: "act2",
    agent_id: "market-analyst",
    agent_name: "Market Analyst",
    text: "Liquidity on WETH/USDC is up 4% week over week.",
    link: "https://example.com/pools/weth-usdc",
    link_meta: {
      title: "WETH/USDC pool overview",
      description: "Depth, volume and fee tier for the pool.",
    },
    created_at: ago(60 * 20),
  },
];

export const taskExecutions: AutonomousExecution[] = [
  {
    id: "run-1",
    task_id: "t1",
    team_id: TEAM_ID,
    agent_id: lead.id,
    target_agent_id: "market-analyst",
    chat_id: "run-chat-1",
    message_id: "run-msg-1",
    trigger: "cron",
    status: "success",
    result: "Posted the weekly market brief.",
    input_tokens: 12_400,
    output_tokens: 1_850,
    cached_input_tokens: 9_000,
    credit_cost: 42,
    message_count: 6,
    cold_start_cost: 0,
    started_at: ago(60 * 24 * 3),
    finished_at: ago(60 * 24 * 3 - 2),
  },
];
