---
description: What agents remember between conversations — memory scopes (team, user, channel, scheduled task) and their topics, how memory is written and ages, how to correct it, and the read-only Memory page. Load when a user asks what an agent remembers, why it remembered or forgot something, or how to change or remove a memory.
---

## How agent memory works

Agents keep long-term memory themselves. When they learn something durable — a standing instruction, a preference, a key fact about your work — they record it, and it's shown to them in later conversations.

Key points:

- **Each agent has its own memory.** The team lead's memory is separate from every other agent's. Telling one agent something doesn't teach the others.
- **The agent decides what to keep**, and only facts that fit a fixed list of topics (below) can be recorded. Passing chatter, status updates, and one-off requests aren't kept. You can ask directly: "Remember that our fiscal year starts in April."
- **Two kinds of entries**: things a person **told** the agent, and things the agent **worked out** itself. What people said always outranks the agent's own findings.
- **Findings age; statements don't.** Something the agent worked out stops being trusted after a while (between about 3 months and a year depending on topic) unless refreshed. What a person stated never expires.
- **Entries are never edited or deleted.** A correction is recorded as a newer entry, and the agent's summary for that topic is rebuilt so the newer one wins. If a person's statement and the agent's finding conflict, it becomes a question the agent will confirm with you.
- **Delegated runs don't use memory.** When the lead (or another agent) calls an agent as a helper, that helper neither reads nor records memory; the calling agent keeps what matters.

## Scopes: whose memory it is

Every conversation has team memory plus one more scope:

- **Team** — shared by everyone in the team you're working for. When another team uses your public agent, that team gets its own separate team memory with the agent.
- **User** — about you personally, across all your conversations with that agent (web and API chats).
- **Channel** — about one chat on Telegram, Slack, Lark, or WeChat, shared by everyone in that chat (replaces user memory there).
- **Scheduled task** — one task's carry-over between runs (replaces user memory for task runs). Task runs start with no chat history, so this is how a task remembers where it left off.

### Topics

- **Team**: team profile, subject facts (the market, clients, accounts, decisions about the work), people and roles, working agreements (how the team wants the agent to work), output conventions (language, format, layout, where results go), resources (the canonical repo, folder, board, or doc for a kind of work — never credentials), domain terms, and hard rules (red lines).
- **User**: preferences (language, format, detail, timezone), role and focus, personal resources (your default repo, folder, or account).
- **Channel**: purpose of the chat, its subject, participation rules (when to answer or stay quiet, whose instructions count), and its conventions.
- **Scheduled task**: setup and scope, cursors (where the last run got to), already-covered items (to avoid repeats), baselines to compare against, blockers and next steps, and method notes.

For a detail missing from the summary, the agent can search its own active findings about the team's subject facts or the current task's tracking topics. The search returns up to five dated matches. It excludes personal and channel memories, evidence, statements and findings at or before the latest statement on that topic.

## Correcting or removing a memory

Tell **the same agent** in a conversation, plainly:

- "That's wrong — the report goes out on Fridays, not Mondays."
- "Forget the rule about not mentioning competitors; it no longer applies."
- For team-wide facts the lead holds, tell the lead.

The agent records the correction as a newer statement, which overrides the old one. There is no button to edit or delete memory entries, and nobody can write memory directly from the web.

To change the lead's behavior in a lasting way, you can also adjust its personality (see the `lead` section) or put procedures in a skill; to change another agent's behavior, edit its system prompt.

## The Memory page

Avatar menu → **Memory** (read-only). It shows, per agent and by topic:

- **Team Memory** — what each agent remembers for the whole team.
- **Your Memory** — what each agent remembers about you. Other members' personal memory isn't shown to you.

Each topic shows what was **told by people** (with dates), what was **worked out by the agent**, and anything still **to confirm**. Channel and scheduled-task memory are not shown on this page.

## Quick answers

- **"Why did the agent forget X?"** It may not have recorded it (it didn't fit a topic), it was the agent's own finding and aged out, or you told a different agent. Tell it again and ask it to remember.
- **"Can I clear an agent's memory?"** Not directly. Tell it what no longer applies and it records that.
- **"Does the lead share what it remembers with other agents?"** Not through memory. When it delegates, it includes the relevant context in its request.
