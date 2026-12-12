package systools

import (
	"cmp"
	"slices"
	"strings"

	"github.com/crestalnetwork/intentkit/server/models"
)

// Memory topics: the closed whitelist, per scope.
//
// Memory is filed by scope (whose memory it is) and topic (what may be
// kept). The whitelist is the guard: a fact that fits no topic is not
// recorded at all, which keeps memory from filling with the last
// conversation instead of what the team taught. A topic earns its slot only
// if some run reads it.
//
// TTLDays bounds findings only. What a person stated never expires:
// silently dropping an instruction is worse than letting it age.

// topicSpec is one registered topic. Guidance is write-side copy, rendered
// into the system prompt (where the agent decides whether to record) and
// into the tool's refusals.
type topicSpec struct {
	Value    string
	Label    string
	Guidance string
	TTLDays  int
}

// retiredTopicTTLDays ages out the findings of a topic dropped from the
// registry, instead of letting them linger under a name nothing reads.
const retiredTopicTTLDays = 180

var scopeTopics = map[string][]topicSpec{
	models.MemoryScopeTeam: {
		{
			"team_profile",
			"Team profile",
			"What this team is and does as it bears on your work for them: " +
				"the business, the products or lines of work, which one is the " +
				"main one, and a line on what each is. An orientation, not a " +
				"dossier — the particulars of the work go under `subject_facts`.",
			365,
		},
		{
			"subject_facts",
			"Subject facts",
			"The durable facts about the work you do for this team: the " +
				"market or the rivals you track, the clients or partners " +
				"involved, the accounts you publish to, what has been decided " +
				"about that work. Facts about the subject, never status or " +
				"progress, and never how you should behave — that is " +
				"`working_agreements`.",
			180,
		},
		{
			"people_and_roles",
			"People and roles",
			"Who is who and who owns what — the mapping that decides whom to " +
				"name, route to, or wait on. Durable ownership only, not who " +
				"happens to be handling something this week.",
			365,
		},
		{
			"working_agreements",
			"Working agreements",
			"How this team wants you to work: when to act versus ask first, " +
				"when to stay out of it, how much effort to spend on a question, " +
				"escalation. Standing rules for the whole team, not one person's " +
				"preferences — those go to that person's `user_preferences`.",
			180,
		},
		{
			"output_conventions",
			"Output conventions",
			"Recurring expectations about the shape of the answer: language, " +
				"length, format, how recurring reports are laid out, where results " +
				"get delivered. Not one-off requests.",
			180,
		},
		{
			"team_resources",
			"Resources",
			"The canonical place for a kind of work — repo, shared folder, " +
				"board, doc, tracker, account — recorded with its NAME, its LINK " +
				"or id, and WHICH work it serves. Never credentials, never an " +
				"inventory of everything.",
			365,
		},
		{
			"domain_terms",
			"Domain terms",
			"The team's own vocabulary: internal names, acronyms, how a metric " +
				"or a status is defined here. What a newcomer would have to be " +
				"told before the rest of the memory reads correctly.",
			365,
		},
		{
			"hard_rules",
			"Hard rules",
			"Red lines: what you must never do, say, or publish for this team, " +
				"and the constraints behind them. One rejection is not a standing " +
				"rule — record the rule when it is stated as one.",
			90,
		},
	},
	models.MemoryScopeUser: {
		{
			"user_preferences",
			"Preferences",
			"How this person wants their own answers: language, format, " +
				"detail, timezone, how much to check in. A recurring preference, " +
				"not this conversation's instruction.",
			180,
		},
		{
			"user_context",
			"Role and focus",
			"Their role and what they durably own or work on, when it changes " +
				"how to help them. Not their task list and not project status.",
			365,
		},
		{
			"user_resources",
			"Personal resources",
			"Their own default repo, folder, account or workspace, with name " +
				"and link — what to reach for when they name none.",
			365,
		},
	},
	models.MemoryScopeChannel: {
		{
			"channel_purpose",
			"Purpose",
			"What this chat is for, who is in it, and which work is in scope " +
				"here. Only what is specifically true of this chat.",
			365,
		},
		{
			"channel_subject",
			"Subject",
			"The durable facts about what this chat is ABOUT: the product, " +
				"client, project or market it concerns, and what has been decided " +
				"about that work here. What is specific to this chat lives here; " +
				"what holds across every chat goes to the team's `subject_facts`. " +
				"Not how you should behave here, and not status or progress.",
			180,
		},
		{
			"participation_rules",
			"Participation rules",
			"When you may answer, post, or must stay quiet in this chat, and " +
				"whose instructions count here. Never infer permission from having " +
				"posted before.",
			180,
		},
		{
			"channel_conventions",
			"Conventions and defaults",
			"This chat's own defaults and recurring shapes: the language, the " +
				"format of a recurring post, where results get delivered, local " +
				"naming. Not a copy of the team's conventions, which you already " +
				"read.",
			180,
		},
	},
	// An autonomous task's memory is its only carry-over between runs:
	// every run starts with a fresh conversation. Inclusion test: will this
	// change what a future run does? There is no run diary. Caps are
	// generous because a missed run must not erase what a late one needs.
	models.MemoryScopeCron: {
		{
			"task_setup",
			"Setup and scope",
			"The resolved context every run needs: ids, destinations, " +
				"inclusion rules, who to address. Never a copy of the task's own " +
				"prompt or schedule; a fact true beyond this task goes to the team.",
			365,
		},
		{
			"source_cursors",
			"Cursors",
			"Where the last run got to — the timestamp, id, or boundary that " +
				"lets the next one resume without gaps or repeats. The newest " +
				"cursor is the whole state, never a history of them.",
			365,
		},
		{
			"dedup_state",
			"Already covered",
			"A bounded rolling list of what has already been posted or " +
				"handled, within this task's no-repeat horizon. Never the content " +
				"itself.",
			180,
		},
		{
			"baselines",
			"Baselines",
			"The snapshot or running tally the next run compares against — " +
				"only the fields it actually compares. The newest replaces the " +
				"last; never a narrative of past runs.",
			180,
		},
		{
			"open_threads",
			"Blockers and next steps",
			"What is unresolved and what the next run should do about it — " +
				"the blocker with its conditional action, the question still " +
				"waiting on a person. Record the resolution to supersede it.",
			180,
		},
		{
			"method_notes",
			"Method notes",
			"What this task learned the hard way and must not rediscover: a " +
				"quirk of a source, a query that works, a trap. A lesson true " +
				"beyond this task goes to the team scope.",
			365,
		},
	},
}

// memoryScopeOrder is the order every surface renders scopes in: broadest
// first, so what the whole team taught frames what one chat, one person or
// one task did. It is also the set of scopes the store knows.
var memoryScopeOrder = []string{
	models.MemoryScopeTeam,
	models.MemoryScopeChannel,
	models.MemoryScopeUser,
	models.MemoryScopeCron,
}

var memoryScopeTitles = map[string]string{
	models.MemoryScopeTeam:    "Team Memory",
	models.MemoryScopeUser:    "User Memory",
	models.MemoryScopeChannel: "Channel Memory",
	models.MemoryScopeCron:    "Cron Task Memory",
}

var memoryScopeBlurbs = map[string]string{
	models.MemoryScopeTeam:    "shared by everyone on the team you are working for",
	models.MemoryScopeUser:    "this person, across every conversation they have with you",
	models.MemoryScopeChannel: "this chat on a channel platform, shared by everyone in it",
	models.MemoryScopeCron:    "this scheduled task — its only carry-over between runs",
}

// memoryTopicTTLs feeds the sweep from the live registry.
var memoryTopicTTLs = func() []models.MemoryTopicTTL {
	var ttls []models.MemoryTopicTTL
	for _, scope := range memoryScopeOrder {
		for _, spec := range scopeTopics[scope] {
			ttls = append(ttls, models.MemoryTopicTTL{Scope: scope, Topic: spec.Value, Days: spec.TTLDays})
		}
	}
	return ttls
}()

// topicIndex is a topic's registry position in its scope, -1 when it is
// not registered.
func topicIndex(scope, value string) int {
	return slices.IndexFunc(scopeTopics[scope], func(s topicSpec) bool { return s.Value == value })
}

func lookupTopic(scope, value string) (topicSpec, bool) {
	if i := topicIndex(scope, value); i >= 0 {
		return scopeTopics[scope][i], true
	}
	return topicSpec{}, false
}

func topicLabel(scope, value string) string {
	if spec, ok := lookupTopic(scope, value); ok {
		return spec.Label
	}
	return value
}

// topicNames lists a scope's topics on one line, for a refusal that has to
// name what was allowed.
func topicNames(scope string) string {
	names := make([]string, len(scopeTopics[scope]))
	for i, s := range scopeTopics[scope] {
		names[i] = "`" + s.Value + "`"
	}
	return strings.Join(names, ", ")
}

// topicGuidance lists a scope's topics with what belongs in each, one per
// line.
func topicGuidance(scope string) string {
	lines := make([]string, len(scopeTopics[scope]))
	for i, s := range scopeTopics[scope] {
		lines[i] = "- `" + s.Value + "` — " + s.Guidance
	}
	return strings.Join(lines, "\n")
}

// compareTopics orders topics by registry position, so a block reads the
// same every turn whatever order its rows came back in; a topic no longer
// registered sorts last, by name. The prompt block and the account page
// share it so they agree on what "last" means.
func compareTopics(scope, a, b string) int {
	rank := func(t string) int {
		if i := topicIndex(scope, t); i >= 0 {
			return i
		}
		return len(scopeTopics[scope])
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a, b))
}
