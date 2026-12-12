---
description: Teams, members and roles (owner/admin/member) and what each can do, inviting and removing members, transferring ownership, leaving and switching teams, creating a team, and the user's own profile (name, avatar, timezone, language) and account settings. Load when a user asks about team membership, permissions, invites, switching teams, or changing their personal profile.
---

## Teams

A team is a shared workspace. The team's agents, lead, scheduled tasks, posts, memory, skills, wallets, links, and credits all belong to the team, and every member works with the same set. One user can belong to several teams.

### Create a team

In the web UI, open the team switcher (the button with the team name, top right) and choose **Create Team**. Enter:
- **Team ID**: 3–20 characters, lowercase letters, digits, and hyphens, starting with a letter and not ending with a hyphen. It must be unused and **cannot be changed later**.
- **Team Name**: 1–100 characters. It can be changed later.

The creator becomes the team's **owner**. An avatar is generated for the team automatically. Which plan a new team gets is described in the billing section.

### Switch teams

Use the team switcher at the top right and pick another team. The app stays on the same page for the new team (or opens its Lead page). The lead and agents only see the team you are currently in. The lead cannot switch teams for you.

## Roles

Each member has one role: **owner**, **admin**, or **member**. Higher roles can do everything lower roles can.

**Member (everyone):**
- Chat with the lead and all team agents. Create, edit, archive, publish, and unpublish team agents.
- Manage scheduled tasks, skills (members can delete only skills they wrote), posts and feeds, subscriptions, and share links.
- View team members, Team Usage, and the team's memory.
- Connect their own personal (user-level) app links.

**Admin, in addition:**
- Edit the team name and avatar (**Team Settings → Team Info**).
- Create invite links, as member or admin.
- Remove members with the **member** role.
- Connect and disconnect the lead's chat channels (Telegram, Slack, Lark, WeChat) and set the default channel.
- Create, update, and delete crypto wallets and set Safe wallet spending limits.
- Connect and remove team-level app links, and remove any member's links.
- Delete any team skill.

**Owner, in addition:**
- Remove anyone, including admins. The owner can't be removed.
- Transfer ownership to another member (see below).

Limits to know:
- A team has exactly **one owner**. Ownership moves only by transfer; invites never grant it.
- Other than the ownership transfer, **roles cannot be changed** after someone joins. To give someone a different role, remove them and invite them again with the right role. Invite links only offer Member or Admin.
- **The owner cannot leave** the team. Transfer ownership first, then leave as an admin.
- The lead cannot invite, remove, or change members. It can list the team's members and their roles (`lead_get_team_info`).

## Inviting members

**Web UI (admins and owners):**
1. Go to **Team Settings** (avatar menu, top right) and click **Invite** in the Members card.
2. Choose the role, **Member** or **Admin**, and click **Generate Invite Link**.
3. Copy the link and send it to the person. **Each link works only once**. Use **Create Another** for more people.

The invited person opens the link, signs in (or signs up), and joins the team automatically. They land on the team's Lead page.

Joining fails if:
- The link was already used, has expired, or is invalid.
- The person is already a member.
- **The team has no free seats.** Seats depend on the plan: No Plan and Free allow 1 member, Pro 3, and Max 15. The error names the plan's seat limit. A team on the Free plan therefore cannot add a second member.

## Transferring ownership

Only the owner can do this, in the web UI:
1. Go to **Team Settings → Members**.
2. Click the crown button next to the member who should become the owner, and confirm.

That member becomes the owner and you become an admin. You can't undo it yourself: only the new owner can transfer ownership back. The lead cannot transfer ownership.

## Removing members and leaving

- **Remove a member:** in **Team Settings → Members**, admins and owners see a remove button next to the members they are allowed to remove (see Roles). Nobody can remove themselves this way. A removed person can rejoin only with a new invite.
- **Leave a team:** open **Personal Account** (avatar menu). The **Teams** list shows every team you belong to with a **Leave** button. The owner cannot leave (transfer ownership first). Leaving removes your access to the team's resources, and you need a new invite to come back.

## Your profile and account

Your profile is personal. It follows you across all your teams.

### In the web UI: Personal Account

Open the avatar menu (top right) and choose **Personal Account**:
- **Avatar**: upload an image (JPEG, PNG, GIF, or WebP, up to 5 MB) or generate one with AI. AI generation is charged to the current team's credits.
- **Display Name**: up to 100 characters.
- **Linked Accounts**: shows your Google account and EVM wallet. You can link a Google account here, which can also move your first team to the Free plan (see billing).
- **Teams**: the teams you belong to, with Leave buttons.
- **Sign Out** is in the avatar menu.

### Through the lead: name, timezone, language

Ask the lead, for example: "Change my name to Alice", "Set my timezone to Tokyo time", or "I prefer replies in Spanish." The lead passes this to its `user-manager` sub-agent, which:
- Only ever changes **your own** profile, never another member's.
- Confirms what will change, then updates only those fields.
- **Name**: up to 50 characters.
- **Timezone**: stored as a standard region name (for example `Asia/Shanghai` or `America/New_York`). Offsets like "GMT+8" are converted to a matching region. It can also be cleared.
- **Language**: stored as a language tag (for example `en`, `zh-CN`, `ja`). It can also be cleared.

**Timezone and language can only be set through the lead.** The web UI has no fields for them. Once set, every agent you talk to is told your timezone and preferred language, and agents reply in that language unless you clearly switch.

## Quick answers

- *"How do I add a teammate?"*: an admin or owner generates an invite link in Team Settings → Invite. Check the team's plan has a free seat.
- *"Why can't I invite anyone?"*: only admins and owners can. You may be a member.
- *"How do I make someone an admin?"*: roles can't be changed. Remove them and send a new Admin invite.
- *"How do I leave a team I own?"*: transfer ownership to another member in Team Settings → Members, then leave from Personal Account.
- *"How do I delete a team?"*: there is no option to delete a team in the app.
- *"Where do I change my language?"*: ask the lead ("reply to me in French from now on").
