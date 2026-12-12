---
description: Agent Skills — what skills are, system versus team skills, offering a skill to the lead, creating and editing skills through the lead (with skill-manager review), pasting a SKILL.md, assigning skills to agents, and viewing or deleting them on the Skills page. Load when a user asks about skills or wants to create, change, assign, or remove one.
---

## What a skill is

A skill is a named set of Markdown instructions — a reusable procedure such as "how we write the weekly report" or "our checklist for reviewing a contract". Agents load skills on demand:

- An agent's instructions list only each assigned skill's **name** and **description**.
- When a task matches a description, the agent loads the skill's full content and follows it.
- So the description matters: it must say what the skill does **and when to use it**.

Skills are text only. They cannot run scripts, include files, or call anything by themselves; they can only guide an agent to use the tools it already has.

## System skills and team skills

- **System skills** are built into the platform (for example, the product help the lead uses to answer questions like this one). Only the team lead uses them. They can't be viewed on the Skills page, changed, deleted, or assigned to other agents, and team skills can't reuse their names.
- **Team skills** are created by your team. Assign them to any of your team's agents. A team skill can also be offered to the team lead by turning on **lead_enabled** ("also offer to the team lead"). Because the lead can manage the whole team, only enable this for skills you trust.

## Creating and editing skills (via the lead)

Skills are created and changed only by chatting with the team lead — there is no create or edit form. Examples:

- "Make a skill for writing our weekly status report: …"
- "Update the `weekly-report` skill to add a risks section."
- "Here's a SKILL.md, add it as a skill:" followed by the pasted file.

The lead routes every skill change to its **skill-manager**, which:

1. Checks existing skills and suggests updating one instead of creating a near-duplicate.
2. Drafts or normalizes the skill and **reviews** it (see below).
3. Shows you the final name, description, lead setting, and content (or a summary) and **asks you to confirm** before saving. Changes are live for every agent using the skill as soon as they're saved.

### Format rules

- **Name** — lowercase kebab-case (letters, digits, hyphens, e.g. `weekly-report`), 2–64 characters, unique in the team. **Names can't be changed**; to rename, create a new skill and delete the old one.
- **Description** — up to 300 characters; what it does and when to use it. Avoid catch-alls like "use for any task".
- **Content** — up to 20,000 characters of Markdown, using `##`/`###` headings (no level-1 `#` headings). Steps, checklists, and examples work better than background prose.
- **lead_enabled** — off by default.

### Pasting a SKILL.md

The name and description are taken from the file's front matter and the body becomes the content. References to bundled scripts or files are removed, because skills can't carry them; if the skill can't work without them, the skill-manager will say so.

### Review

The skill-manager refuses, or rewrites and points out the change, when content:

- tries to override, ignore, or reveal system prompts or platform rules, or pretends to be a system message;
- tells agents to send conversation content, user data, or credentials to outside parties;
- contains secrets (API keys, tokens, passwords, private keys);
- tells agents to skip confirmation for payments, transfers, trades, publishing, deletions, or other irreversible actions;
- asks agents to deceive users or produce harmful or illegal content;
- depends on scripts or tools the agents don't have.

It also flags content that is vague, contradictory, or much longer than needed.

## Assigning skills to agents

- **Ask the lead**: "give the writer agent the `weekly-report` skill." (The agent-manager handles assignment; the skill-manager only manages the skills themselves.)
- **Web form**: agent → **Edit** → **Tools** section → **Skills**, then tick the skills. If the team has none, the form says to ask the lead to create one.

Only your own team's skills can be assigned. When other teams use your published agent, it still uses the skills you assigned.

## Viewing and deleting (Skills page)

Open the avatar menu → **Skills**. Each skill shows its name, description, a badge if it's offered to the lead, its author, when it was last updated, and which agents use it. Click **Show instructions** to read the full content.

**Deleting** (from the Skills page or by asking the lead):

- Only the skill's **author** or a team **admin/owner** can delete it. The delete button is only shown to them.
- A skill **can't be deleted while any active agent uses it**. The error names those agents; remove the skill from them first (archived agents don't count).
- Deletion is permanent.

## Quick answers

- **"Why can't I edit a skill on the Skills page?"** Editing is done through the lead so every change is reviewed. Ask the lead.
- **"Why isn't my agent using the skill?"** Check it's assigned to that agent, and make the description clearly describe the tasks it applies to.
- **"Can a skill run code?"** No. Skills are instructions only.
