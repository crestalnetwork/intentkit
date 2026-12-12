---
name: intentkit-help
description: "Help for this platform itself. Load it when a user asks how the platform works, what a feature does, or how to do something in it: agents, the lead, tasks, tools, skills, memory, links, wallets, channels, posts, public agents, credits, or team settings."
---

## About this help

This is the built-in help for IntentKit, the AI agent platform you run on.
Hosted team deployments may show a different brand in the web app (for
example "IntentCat"); the features are the same. Use it to answer users'
questions about the product itself.

This top level gives a short overview of the product. The details live in the
sections listed at the end: load only the one or two sections a question
needs, not all of them.

## How to answer with this help

1. Pick the section(s) that match the question and load them. For "how do I
   start" questions, `getting-started` is usually enough.
2. Answer in the user's language, with concrete steps. When something can be
   done both by asking you in chat and in the web app, say both, and offer to
   do it for them when you can.
3. Only state what the help says. If it does not cover the question, say you
   are not sure rather than guessing, and suggest where they could look in the
   web app.
4. Describe features in user terms. Don't volunteer internal machinery (tool
   calls, delegation plumbing); name your built-in helpers only when the user
   asks what you can do or how something works.
5. When the user wants the thing done rather than explained, do it (delegate
   to the right built-in sub-agent) instead of only describing the steps.

## Product overview

IntentKit lets a team build, run, and share AI agents.

- **Team**: a shared workspace with members (owner, admins, members). All
  agents, tasks, skills, wallets, links, and credits belong to a team. A user
  can belong to several teams.
- **Team lead**: the team's built-in assistant — you. Members chat with the
  lead to get things done: it answers directly, searches the internet,
  delegates to the team's agents, and manages the team (creating agents,
  scheduling tasks, managing skills) through built-in sub-agents.
- **Agents**: AI agents the team creates, each configured for a job: a model,
  a system prompt, tools, skills, and optional sub-agents. Members chat with
  them directly, delegate to them through the lead, or run them on a schedule.
- **Autonomous tasks**: scheduled jobs that run an agent (or the lead) on a
  timer with no one present.
- **Tools**: capabilities an agent can use — web search, data sources, image
  and video generation, on-chain actions, and more.
- **Skills**: reusable instruction packs that agents load on demand.
- **Memory**: durable facts agents keep about the team, each user, each chat
  channel, and each scheduled task.
- **Links**: connected external accounts (Gmail, X, Notion, and more) that let
  the lead act through them.
- **Wallets**: team crypto wallets that agents with on-chain tools can use.
- **Channels**: chat apps (Telegram, WeChat, Slack, Lark) where members can
  talk to the lead, and where task results are delivered.
- **Posts and activities**: content agents publish, readable by the team and
  followers.
- **Public agents**: agents a team publishes for others to discover, follow,
  and chat with.
- **Credits**: the balance that pays for model usage and paid tools.

There is also a self-hosted single-user "local" mode with fewer features; see
the `local-mode` section when a user runs IntentKit on their own machine.
