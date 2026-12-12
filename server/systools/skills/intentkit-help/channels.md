---
description: Chat channels for talking to the team lead from Telegram, WeChat, Slack and Lark/Feishu — how an admin connects each one, how chats are bound, what users can do there, the default push channel and the /default command, WeChat's 24-hour push window, and per-agent channel prompts. Load when a user asks about using the lead from a messaging app or getting notifications there.
---

## What channels are

Channels let the team talk to its **team lead** from a messaging app instead of the web page. Four apps are supported: **Telegram, WeChat, Slack and Lark/Feishu**. Each team can connect each app once. The platform runs one official bot or app for each messaging service, and each team connects its own chats or workspace to it.

Manage channels on **Lead** → **Channels** (in the lead page's sidebar).

- Every member can see which channels are connected and which chats are bound.
- Only team **admins and owners** can connect or disconnect a channel or unbind a chat.

## Connecting each app

### Telegram

1. On Channels, connect Telegram. You then get a bind link to the official bot.
2. Open the link and choose a group. The bot joins and binds that group to your team. You can also add the bot to a chat and send `/bind <code>` there, using the code shown on the page.
3. The bot confirms with "This chat is now connected to your team."

You can bind several chats. They are listed on the Telegram card, and an admin can unbind any of them. If the page says "Bot username not configured on the server", Telegram isn't available on this deployment.

### WeChat

1. On Channels, click **Connect WeChat**. A QR code appears.
2. Scan it with WeChat and confirm. The page saves the connection automatically.
3. Chat with the bot in WeChat.

If the QR code expires, start again.

### Slack

1. On Channels, click **Add to Slack**. Slack's authorization page opens.
2. Approve the app for your Slack workspace. You return to the app, and the card shows the workspace name.
3. Message the app directly, or @mention it in a channel it has been added to.

### Lark / Feishu

1. On Channels, click the authorize button for Lark.
2. Approve the app for your Lark/Feishu organization. The card then shows the organization as connected.
3. Message the bot in Lark.

Slack and Lark authorization must be finished by the same admin who started it, while signed in.

## What you can do in a channel

- Chat with the team lead just as on the web: ask questions, delegate work to team agents, and manage tasks, agents, skills and so on.
- Send attachments such as images and files. Slack, Lark and WeChat also forward voice and other media.
- Where the app supports it, the lead can show choice buttons and cards. Slack and Lark use their native interactive messages. Telegram shows buttons. **WeChat shows no interactive cards**, and replies use only the Markdown WeChat supports.
- Channel conversations are saved in the lead's chat history. The default channel's conversation can be read, but not answered, on the web under **Lead** → **Default Channel**.

In channels, senders are matched to platform users by their chat account. Senders the platform doesn't recognize are treated as the **team owner**. So in a bound group, everyone effectively talks to the lead with the owner's access, including the owner's personal linked accounts. Only bind chats whose members you trust.

## Default push channel

The team has one **default push channel**: one specific chat that receives proactive messages. It gets:

- **Activities** published by the team's agents, formatted as "[Agent name] text" plus a link. This is how scheduled-task results reach a chat app: the task's prompt must tell an agent to publish an activity. See the `tasks` section.
- Errors from scheduled tasks pinned to a specific agent, because those errors are posted as activities.

To choose the push chat, send **`/default`** in that chat. The bot replies "This chat is now the default push channel." This works in Telegram, WeChat, Slack and Lark. The first Telegram chat a team binds becomes the default automatically if no default was set yet. On Slack, Lark and WeChat, send `/default` once to start receiving pushes.

If no default chat is set, or that channel has been disconnected, pushes are silently skipped. They are not queued.

### WeChat push window

WeChat only lets the bot send proactive messages to someone who has messaged it within the last 24 hours. About 30 minutes before that window closes, the lead sends a short reminder in the default WeChat chat with a summary of the team's agents and active tasks. Reply with anything to keep receiving pushes. After the window closes, pushes to WeChat are skipped until the user writes again.

## Disconnecting

An admin can click **Disconnect** on a channel card. This removes the connection, its settings and every chat bound to it for this team. On Telegram, an admin can also unbind a single chat without disconnecting the rest.

## Per-agent channel prompts

Agents can carry extra instructions that apply only when the conversation comes from a certain app: a **Telegram prompt** and a **WeChat prompt**. These are useful for app-specific tone or formatting. When the lead delegates from a channel chat, the agent it calls runs with that channel's context, so the matching prompt applies. There are no per-agent prompts for Slack or Lark. These fields aren't on the web agent form. Ask the lead, whose agent-manager can set them on an agent.

An individual agent can also run its own separate Telegram bot using a BotFather token. This too is configured through the lead. It is separate from the team's official Telegram channel described above.
