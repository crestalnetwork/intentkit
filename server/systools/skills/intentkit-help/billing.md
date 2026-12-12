---
description: Credits and billing — which team pays, what uses credits, the kinds of credits and how they refill, team plans, the Team Usage page, the hourly budget, and what happens when credits run out. Load when a user asks about cost, credits, balance, plans, usage, or an "insufficient credits" / "budget exceeded" message.
---

## The basics

- Usage is measured in **credits**, and credits belong to a **team**, not to an individual user. Every member's usage draws from the same team balance.
- Credit costs are derived from the actual underlying cost (model tokens, tool prices) plus a platform fee.
- Some deployments run with billing turned off. In that case usage is still recorded but nothing is deducted.

## Which team pays

- **Chatting in the web app** (with the lead or any agent): the team you are currently working in pays.
- **Chatting with another team's public agent**: your own team pays. The agent's owners do not pay for your usage.
- **Delegation**: when the lead or an agent calls another agent, the cost goes to the team that started the conversation.
- **Autonomous (scheduled) tasks** and agents reached through their own entrypoints (such as an agent's own Telegram bot, the API, or x402 payments): the agent's own team pays.

## What uses credits

- **Model usage (LLM tokens)**: every model response is charged by the input, output, and cached tokens it used, at the model's price. Stronger models cost more per token, and cheaper "lite" models cost less. Built-in web search by the model is charged per search.
- **Tool calls**: each *successful* tool call is charged that tool's price. Most tools have a small flat per-call price. Some costly tools (for example image generation) have a higher price, and video generation is charged according to what the provider actually billed. Failed tool calls are not charged.
- **Model calls made inside tools**: some built-in tools run their own model call, such as web search, reading a web page, and recording memory. Those tokens are charged too.
- **Generating an avatar** for a team or profile picture with AI is charged to the team. It is refused up front if the team does not have enough credits.

A platform fee is added on top of the raw model and tool cost.

## Kinds of credits

The Team Usage page shows up to three balances:
- **Free credits**: refilled once a day (at 00:00 UTC) by the team's daily refill amount, up to the team's free-credit quota. They never accumulate beyond the quota.
- **Reward credits**: granted as rewards or bonuses.
- **Paid credits**: permanent credits, including monthly plan credits.

Credits are spent in that order: free first, then reward, then paid.

## Team plans

Each team has a plan. The Team Usage page shows the plan name, description, price, seats, and expiry date (if any). The plans are:

| Plan | Free-credit quota | Daily refill | Monthly paid credits | Seats |
|---|---|---|---|---|
| No Plan | 0 | 0 | 0 | 1 |
| Free | 50 | 10 | 0 | 1 |
| Pro | 1,000 | 500 | 10,000 | 3 |
| Max | 10,000 | 5,000 | 100,000 | 15 |

Plan numbers and prices can change; the Team Usage page shows the current
plan's details and price and is the authority.

- **Seats** limit how many members a team can have. Joining with an invite fails once the team is full (see the team section).
- **Monthly paid credits** are added once a month while a Pro or Max plan is active.
- **How a team gets the Free plan:** the first team a user creates gets the Free plan if the user signed up with Google, or with an EVM wallet holding more than about $20. Otherwise it starts on No Plan. If the user later links a Google account (Personal Account → Linked Accounts → Link), their first team is moved from No Plan to Free. Other teams a user creates start on No Plan.
- The web app has **no screen for buying credits, topping up, or upgrading a plan**. Users who want a higher plan or more credits must contact the platform operator. Neither the lead nor any agent can change a plan or add credits.

## Where to see usage

**Web UI:** open the avatar menu (top right) and choose **Team Usage**. Any team member can open it. It shows:
- **Plan**: the current plan and its details.
- **Credit Balance**: free credits against the quota (with the daily refill amount), reward credits, and paid credits.
- **Recent Activity**: the latest 50 credit events. Each shows its type (Message, Tool Call, Refill, Plan Credit, Recharge, Reward, and so on), the tool name or model, the agent, the time, and the amount (+ for income, − for spending).

**Ask the lead:** the lead cannot look up the credit balance or usage history. Send users to **Team Usage**. The lead can explain how billing works from this section.

## When credits run out

- A new message is accepted as long as the team's total balance is **above zero**. A single conversation turn may push the balance below zero. It is never cut off halfway for lack of credits.
- Once the balance is zero or negative, new messages get the reply **"You don't have enough credits to complete this action."** This applies to the lead, all agents, and scheduled tasks that the team pays for.
- To continue, the team needs more credits: wait for the next daily free-credit refill (if its plan has one) or get more credits from the platform operator. A negative balance counts against new credits, so the total must climb back above zero before messages are accepted again.

## Hourly budget

The platform may set an **hourly spending cap on model usage** for each team. When a team goes over it, new messages get **"Hourly budget exceeded. Please try again later."** The count resets at the start of each hour (UTC). This cap is set by the platform, not by the team, and cannot be changed from the app.

## Tips for spending less

- Use a cheaper or "lite" model for simple agents (ask the lead: "switch the Summary agent to a cheaper model").
- Give agents only the tools they need.
- Start a new chat for unrelated topics. Long conversations send more context on every turn.
- Check scheduled tasks. They run and spend credits even when nobody is watching.
