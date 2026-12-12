---
description: How the self-hosted single-user local mode differs from the hosted team version — no sign-in or teams, one implicit account, flatter page layout, fewer channels, and no publishing flow. Load when a user runs IntentKit locally or asks why a team feature (members, invites, usage, roles, Slack/Lark, publishing) is missing.
---

## What local mode is

IntentKit can be self-hosted in a **local, single-user mode** with its own bundled web app. It runs the same agent engine as the team version — the same team lead and built-in helpers, agents, tools, models, skills, memory, and scheduled tasks — but for exactly one person on a trusted machine or network.

Everything in the other help sections applies, except for the differences below.

## Key differences

### No sign-in, one implicit account

- There is **no login and no authentication**. Anyone who can reach the web app or its API has full control, so don't expose it publicly.
- There is a single built-in team and a single built-in user, both named `system`. All agents, tasks, skills, memory, wallets, and links belong to that one account.
- There are no **members, roles, or invites**, no team switcher, no **Create Team**, and no **Personal Account**, **Team Settings**, or **Team Usage** pages.
- Permission rules that depend on roles don't apply: you can delete any skill (still refused while an agent uses it), connect channels, link apps, and create wallets yourself.

### Page layout

All pages are in the top navigation bar, at simple paths (no team in the URL):

- **Lead** (`/lead`, the home page), with **Channels** and **Default Channel** in its sidebar
- **Agents** (`/agents`; an agent at `/agent/<id>`, new agent at `/agent/new`)
- **Tasks** (`/tasks`)
- **Timeline** (`/timeline`) and **Posts** (`/posts`)
- **Discover** (`/discover`)
- **Links** (`/links`) — external app accounts for the lead
- **Wallets** (`/wallets`) — crypto wallets
- **Memory** (`/memory`) — read-only; shows team memory and the local user's memory
- **Skills** (`/skills`) — list of team skills; each skill also has its own page (`/skills/<name>`) with its full content and a delete button

In the team version, Links, Wallets, Memory, and Skills live under the avatar menu instead.

### Chat channels

- Local mode offers only **Telegram** and **WeChat** for talking to the lead from a chat app.
- **Telegram**: you create your own bot with @BotFather and paste its **bot token** on the Channels page. Then send the shown **verification code** from a Telegram chat or group to activate that chat with your bot.
- **WeChat**: connect by scanning a QR code.
- **Slack** and **Lark/Feishu** are not available locally (they use the hosted platform's official apps).

### Publishing and Discover

- The local web app has **no Publish flow** for agents (no form for a public description, examples, or tags).
- **Discover** lists only the public agents, posts, and activities that exist in this installation.

### Other notes

- Agent creation, editing, and archiving work the same way (**Edit** and **⋯ → Archive** on the agent page), with the same field rules: permanent slugs, no level-1 headings in the system prompt, and so on.
- Skills are still created and edited only by chatting with the lead; the Skills page can view and delete.
- Tasks work the same (cron in UTC, minimum 5-minute interval, **Run Now** on a task's page).
- Which models and tools are available depends entirely on the API keys configured for your installation. If a model or tool you expect isn't offered, it isn't configured.
- The user-manager still manages the one local user's name, timezone, and language.

## Quick answers

- **"How do I add a teammate?"** Local mode is single-user; use the hosted team version for multiple people.
- **"Where are team settings / usage?"** They don't exist locally.
- **"Why can't I connect Slack?"** Only Telegram and WeChat are supported in local mode.
- **"How do I publish an agent?"** The local web app has no publish page.
