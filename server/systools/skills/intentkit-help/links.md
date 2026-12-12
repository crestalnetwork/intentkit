---
description: Linking external app accounts (Gmail, Outlook, Google Calendar, LinkedIn, Twitter/X, Notion, GitHub, Jira, Stripe and more) so the lead can act through them — which apps exist, personal vs team links, who can manage them, how to link and unlink, and how the lead uses them. Load when a user asks about connecting or using an outside app or account.
---

## What links are

A link connects one external app account, such as a Gmail inbox or an X account, to the team. Once linked, the **team lead** can act through that account. Links are handled by Composio, an integration service, which runs the provider's normal sign-in and permission screen.

Links are only available if the platform has Composio set up. If it doesn't, the Team Links page says "Links are not available on this deployment" and nothing can be linked.

## Available apps

Only apps on this list can be linked.

**Personal apps** (each member links their own account):

- Gmail — read, search and send email
- Outlook — read, send and organize mail and calendar events
- Google Calendar — view, create and update events
- LinkedIn — create posts and manage the profile

**Team apps** (linked once, shared by the whole team):

- Twitter / X — post, search and read tweets
- Supabase — manage projects, run SQL, deploy functions
- Notion — read and write pages and databases
- Airtable — read and write records
- Google Docs, Google Sheets, Google Slides, Google Drive — documents, spreadsheets, presentations, files
- Linear — issues and projects
- GitHub — repositories, issues, pull requests
- Jira — issues and boards
- Stripe — query customers, payments and invoices

The same app can be linked more than once, for example two X accounts.

## Personal vs team links: who can do what

- **Personal apps:** any member can link their own account. Other members never see it, and the lead uses it only when talking to that member. The owning member or a team admin/owner can unlink it.
- **Team apps:** only team **admins or owners** can link or unlink them. Every member can see them, and the lead uses them for everyone on the team.

## How do I link an account?

In the web UI:

1. Open the account menu (top right) → **Team Links**.
2. Find the app, using the search box or the category filters if needed. Personal apps are under "Personal apps" and team apps under "Team apps".
3. Click **Link**, or **Add** if the app already has an account linked.
4. Your browser goes to the provider's sign-in and consent screen. Approve access.
5. You are sent back to the app and the account appears under that app, labeled with its email, handle or workspace name when available.

The person who starts a link must be the one who finishes it, while signed in. If you start linking the same app again before finishing, the earlier unfinished attempt is cancelled.

The lead cannot link accounts itself. When someone asks about an app that isn't linked, the lead should send them to the Team Links page and explain who can link it: a team admin for team apps, or the user themselves for personal apps.

## How do I unlink?

On **Team Links**, click the unlink button next to the account and confirm. The account is removed from the team and disconnected at Composio. You can unlink your own personal accounts. Only admins/owners can unlink team accounts.

## How the lead uses linked accounts

- Linked accounts give the lead extra tools whose names start with `COMPOSIO_`. It uses them to find and run actions in the linked apps, and it prefers them whenever a request involves one of those apps.
- In each conversation, the lead can use the team links plus the personal links of the person it is talking to.
- Only the team lead has these tools. Regular team agents do not use links directly. If the work involves a linked app, ask the lead.
- New and removed links take effect in the lead's next reply. You don't need to restart anything.
- In **scheduled tasks** that run through the lead, the lead acts as the team owner. It can use team links and the owner's personal links. A manual Run Now uses the clicking member's personal links instead. Tasks pinned to a specific agent cannot use links.
- In **chat channels** (Telegram, WeChat, Slack, Lark), senders the platform doesn't recognize are treated as the team owner. So in channel chats the lead generally has the owner's personal links.

## Status and troubleshooting

- A link can stop working if the provider expires or revokes access, for example after a password change or removed consent. Opening the Team Links page refreshes each account's status from the provider. An account that is no longer active stops being offered to the lead.
- To fix a broken link, unlink the account and link it again.
- "Could not start linking" usually means the integration service is temporarily unavailable. Try again later.
- A member who isn't an admin will not see Link or Unlink buttons on team apps.
