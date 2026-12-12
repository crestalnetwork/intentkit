---
description: Scheduled (autonomous/cron) tasks — what they are, how to create, edit, pause, run and delete them via the lead or the Tasks page, schedule format, who runs them, where results and errors show up, task memory, and limits. Load when a user asks about recurring, scheduled, timed or background jobs.
---

## What a task is

An autonomous task is a prompt that runs on a schedule without anyone chatting. Tasks belong to the team, not to a single agent. Each task has:

- **Name** (optional, up to 50 characters) and **Description** (optional, up to 200 characters).
- **Schedule** — a cron expression (required).
- **Prompt** — the instructions each run follows (required, up to 20,000 characters).
- **Target agent** (optional) — see "Who runs a task" below.
- **Enabled** — on or off.

Every member of the team can view, create, edit, run and delete the team's tasks. No admin role is needed.

## Who runs a task

- **Target agent set:** each run goes straight to that agent. This is cheaper and more predictable. The target must be an active (not archived) agent of the same team.
- **No target agent:** each run goes to the team lead, which reads the prompt and decides which agent(s) to delegate to. In that case the prompt should say clearly what to do, for example which agent to use.

Scheduled runs are carried out on behalf of the team owner. A manual "Run Now" is carried out on behalf of the member who clicked it.

## Schedule format

Schedules use standard 5-field cron: `minute hour day-of-month month day-of-week`. **All times are UTC.** Convert from the user's local time before you set a schedule.

Examples:

- `*/5 * * * *` — every 5 minutes (the shortest allowed)
- `0 */2 * * *` — every 2 hours
- `0 9 * * *` — every day at 09:00 UTC
- `0 9 * * 1-5` — weekdays at 09:00 UTC

Runs must be at least 5 minutes apart. The platform rejects a bare `*` in the minute field, minute steps under 5 (such as `*/2`) when the hour is `*`, and minute lists or ranges (such as `0,1,2` or `0-10`) when the hour is `*`.

## How do I create, change or remove a task?

### Ask the lead

Tell the lead what should happen and when, for example: "Every weekday at 9am Berlin time, have the Research agent summarize crypto news." The lead passes this to its **task-manager** sub-agent. That sub-agent can list team agents, list tasks, and add, edit or delete tasks. Changes apply right away.

- To pause a task without losing it, ask the lead to disable it. Disabling is better than deleting for a temporary stop.
- To stop pinning a task to one agent, ask the lead to clear the target agent. Runs then go through the lead.
- To have a task check a condition, such as "tell me when X happens", the lead can schedule a check every 5 minutes. Unless the user wants the check to run forever, the prompt should tell the task to delete itself once the condition is met. Only lead-run tasks can do this, because a directly targeted agent has no task-management tools.
- The lead cannot trigger an immediate run. Use Run Now on the web page for that.

### Use the web UI

Open **Tasks** in the top navigation.

- **New Task** opens a form with Name, Description, Cron Schedule, Target Agent (optional; leave it empty to let the team lead decide), Prompt and Enabled.
- Each task card shows a readable schedule, the next run time, the target agent and who created the task. Its menu has **View Runs**, **Enable/Disable**, **Edit** and **Delete**.
- **View Runs** opens the task's page. There, **Run Now** starts a manual run. This also works for disabled tasks, which is handy for testing.

Schedule changes are picked up within about a minute.

## Where results go

- **Run history:** each run is recorded on the task's page under Runs. A run shows its status (running, success or error), whether it was manual, its start and finish times, tokens used, credits spent, and either the start of the final reply or the error. You can open a run to read its full message log.
- **Nothing is sent to chat apps automatically.** A run's reply stays in its run log. To get results into Telegram, WeChat, Slack or Lark, the prompt must tell an agent to publish an **activity**. Activities appear on the team Timeline and are pushed to the team's default push channel as "[Agent name] text", plus a link if there is one. Only regular agents that have activities enabled can publish them. The lead cannot, so a lead-run task has to delegate the publishing step to such an agent. See the `channels` section for how to set the default push channel.
- Posts written by a task appear under **Posts**. A post itself is not pushed to chat apps, but publishing a post also creates an activity with a link to it, and that activity is pushed.

## Task memory

Runs never keep conversation history. Every run starts fresh. To carry facts from one run to the next, such as "last item processed", "already reported" or a baseline to compare against, the prompt should tell the agent to save them with the `record_memory` tool. Each task has its own private task memory for this. Task memory is internal: it does not appear on the Memory page.

## Limits and failure behavior

- Only one run of a task can be in progress at a time. If a scheduled run comes due while the previous one is still going, the new run is skipped. Run Now is refused with "Task is currently running, try again later."
- A run stuck for more than 30 minutes (for example after a server restart) is marked as an error with the reason "interrupted" the next time the task tries to run.
- A run fails if the agent returns a system error or nothing at all. The run is then marked **error** with the reason. For tasks with a target agent, the error is also posted as an activity by that agent, so it can show up on the Timeline and in the default push channel.
- A task can't ask anyone questions mid-run. The agent must decide on its own.
- Runs cost credits like normal chats, including LLM and tool usage.
- Deleting a task also deletes its run history. This cannot be undone.
- Tasks of a team without an owner are not scheduled.
