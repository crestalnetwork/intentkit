package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"charm.land/fantasy"

	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
)

// History compaction keeps a thread's model context within a budget that
// depends on how long the thread has been idle: a hot thread (provider
// cache warm) may grow large, a cold one is summarized aggressively because
// re-reading it costs full price anyway.
const (
	hotWindow  = time.Hour
	warmWindow = 24 * time.Hour
)

const summaryPrompt = `You are compacting an AI agent's conversation history. The messages below will be REPLACED by your summary, so it must capture everything the agent still needs to continue the conversation seamlessly.

Write the summary in the language predominantly used in the conversation.

Cover, when present:
1. The user's goals and requests — what they asked for, what was delivered, what is still pending.
2. Key facts, decisions, and conclusions, with the reasoning behind them.
3. Important tool results: data fetched, resources created or modified, identifiers, URLs, addresses, amounts.
4. User preferences and personal details revealed in the conversation.
5. Unresolved questions and agreed next steps.

Earlier summaries may appear among the messages; merge their content into one coherent summary instead of referring to them. Respond with the summary only — no preamble, no commentary.

<messages>
%s
</messages>`

const progressSummaryPrompt = `You are compacting an AI agent's in-progress work on a request. The request stays in the conversation as it is; the work steps below will be REPLACED by your summary, so it must capture everything the agent still needs to finish the request.

Write the summary in the language predominantly used in the request.

Cover, when present:
1. What has been done toward the request so far, and what remains.
2. Important tool results: data fetched, resources created or modified, identifiers, URLs, addresses, amounts.
3. Findings and decisions, and approaches that were tried and did not work.

An earlier progress summary may appear among the steps; merge its content into one coherent summary instead of referring to it. Do not restate the request. Respond with the summary only — no preamble, no commentary.

<request>
%s
</request>

<steps>
%s
</steps>`

const (
	historySummaryIntro  = "Here is a summary of the earlier conversation:"
	progressSummaryIntro = "Here is a summary of your earlier work on the current request " +
		"(the older tool steps it replaces were removed to save context):"
	truncatedMarker = "\n... [truncated for summarization]"
)

// estimateText approximates the tokens of s: ~4 bytes per token for ASCII,
// one token per other rune (CJK text is far denser than 4 chars/token).
func estimateText(s string) int {
	ascii, other := 0, 0
	for _, r := range s {
		if r < utf8.RuneSelf {
			ascii++
		} else {
			other++
		}
	}
	return ascii/4 + other
}

// estimateMessages approximates the prompt tokens of messages.
func estimateMessages(msgs []fantasy.Message) int {
	n := 0
	for _, m := range msgs {
		n += 3
		for _, p := range m.Content {
			switch v := p.(type) {
			case fantasy.TextPart:
				n += estimateText(v.Text)
			case fantasy.ReasoningPart:
				n += estimateText(v.Text)
			case fantasy.ToolCallPart:
				n += estimateText(v.ToolName) + estimateText(v.Input)
			case fantasy.ToolResultPart:
				n += estimateText(toolResultText(v.Output))
			case fantasy.FilePart:
				n += 85
			default:
				n += 10
			}
		}
	}
	return n
}

func toolResultText(o fantasy.ToolResultOutputContent) string {
	switch v := o.(type) {
	case fantasy.ToolResultOutputContentText:
		return v.Text
	case fantasy.ToolResultOutputContentError:
		if v.Error != nil {
			return v.Error.Error()
		}
	case fantasy.ToolResultOutputContentMedia:
		return v.Text
	}
	return ""
}

func storedMessages(v []models.StoredMessage) []fantasy.Message {
	out := make([]fantasy.Message, len(v))
	for i := range v {
		out[i] = v[i].Message
	}
	return out
}

// isUserTurn reports whether m is a message written by the user (not a
// summary or a tool result).
func isUserTurn(m models.StoredMessage) bool {
	return m.Message.Role == fantasy.MessageRoleUser && !m.IsSummary
}

// roundStarts returns the indexes where conversation rounds begin: a user
// message not directly preceded by another user message (text and media
// sent together form one round).
func roundStarts(v []models.StoredMessage) []int {
	var starts []int
	for i := range v {
		if isUserTurn(v[i]) && (i == 0 || !isUserTurn(v[i-1])) {
			starts = append(starts, i)
		}
	}
	return starts
}

// compactPlan describes which spans to summarize.
type compactPlan struct {
	head     []models.StoredMessage // kept before the history summary
	middle   []models.StoredMessage // summarized as history
	tail     []models.StoredMessage // kept after the history summary
	request  []models.StoredMessage // current round's leading user messages
	progress []models.StoredMessage // current round steps summarized as progress
	recent   []models.StoredMessage // current round steps kept verbatim
}

// planCompaction splits the view into kept and summarized spans. cold is
// the cold-tier threshold, which also bounds what is kept verbatim.
func planCompaction(v []models.StoredMessage, cold int) (compactPlan, bool) {
	starts := roundStarts(v)
	var plan compactPlan
	if len(starts) == 0 {
		return plan, false
	}
	cur := starts[len(starts)-1]
	before, current := v[:cur], v[cur:]
	changed := false

	// History before the current round.
	complete := starts[:len(starts)-1]
	preamble := before
	if len(complete) > 0 {
		preamble = before[:complete[0]]
	}
	switch {
	case len(complete) == 0:
		if hasNonSummary(preamble) {
			plan.middle = preamble
			changed = true
		} else {
			plan.tail = preamble
		}
	case len(complete) == 1:
		if hasNonSummary(preamble) {
			plan.middle = preamble
			changed = true
		} else {
			plan.head = preamble
		}
		plan.tail = before[complete[0]:]
	default:
		firstEnd := complete[1]
		last := complete[len(complete)-1]
		head := stripRound(before[complete[0]:firstEnd])
		previous := before[last:]
		middle := append(append([]models.StoredMessage{}, preamble...), before[firstEnd:last]...)
		if estimateMessages(storedMessages(head))+estimateMessages(storedMessages(previous)) > cold {
			plan.middle = before
			changed = true
		} else if hasNonSummary(middle) || len(head) < firstEnd-complete[0] {
			plan.head, plan.middle, plan.tail = head, middle, previous
			changed = true
		} else {
			plan.head, plan.tail = before[:last], previous
		}
	}

	// In-round compaction: a long tool loop inside the current round.
	plan.recent = current
	if estimateMessages(storedMessages(current)) > cold {
		lead := 0
		for lead < len(current) && isUserTurn(current[lead]) {
			lead++
		}
		steps := stepStarts(current, lead)
		if len(steps) > 1 {
			budget := cold / 2
			keepFrom := steps[len(steps)-1]
			for i := len(steps) - 2; i >= 0; i-- {
				size := estimateMessages(storedMessages(current[steps[i]:]))
				if size > budget {
					break
				}
				keepFrom = steps[i]
			}
			if keepFrom > lead {
				plan.request = current[:lead]
				plan.progress = current[lead:keepFrom]
				plan.recent = current[keepFrom:]
				changed = true
			}
		}
	}
	return plan, changed
}

// stepStarts returns indexes of assistant messages from 'from' on: a step
// is an assistant message plus the tool results answering it.
func stepStarts(v []models.StoredMessage, from int) []int {
	var out []int
	for i := from; i < len(v); i++ {
		if v[i].Message.Role == fantasy.MessageRoleAssistant {
			out = append(out, i)
		}
	}
	return out
}

func hasNonSummary(v []models.StoredMessage) bool {
	for _, m := range v {
		if !m.IsSummary {
			return true
		}
	}
	return false
}

// stripRound reduces a round to its user message(s) and the first text
// reply, dropping tool calls and reasoning.
func stripRound(round []models.StoredMessage) []models.StoredMessage {
	var out []models.StoredMessage
	i := 0
	for i < len(round) && isUserTurn(round[i]) {
		out = append(out, round[i])
		i++
	}
	var reply, lastText string
	for _, m := range round[i:] {
		if m.Message.Role != fantasy.MessageRoleAssistant {
			continue
		}
		text, hasCalls := assistantText(m.Message)
		if text == "" {
			continue
		}
		lastText = text
		if !hasCalls && reply == "" {
			reply = text
		}
	}
	if reply == "" {
		reply = lastText
	}
	if reply != "" {
		out = append(out, models.StoredMessage{Message: fantasy.Message{
			Role:    fantasy.MessageRoleAssistant,
			Content: []fantasy.MessagePart{fantasy.TextPart{Text: reply}},
		}})
	}
	return out
}

func assistantText(m fantasy.Message) (text string, hasCalls bool) {
	var b strings.Builder
	for _, p := range m.Content {
		switch v := p.(type) {
		case fantasy.TextPart:
			b.WriteString(v.Text)
		case fantasy.ToolCallPart:
			hasCalls = true
		}
	}
	return strings.TrimSpace(b.String()), hasCalls
}

// renderForSummary renders messages as tagged text for the summarizer.
func renderForSummary(msgs []models.StoredMessage, capChars int) string {
	var b strings.Builder
	for _, sm := range msgs {
		m := sm.Message
		var body strings.Builder
		for _, p := range m.Content {
			switch v := p.(type) {
			case fantasy.TextPart:
				body.WriteString(v.Text)
			case fantasy.ToolCallPart:
				fmt.Fprintf(&body, "\n[tool call %s: %s]", v.ToolName, v.Input)
			case fantasy.ToolResultPart:
				body.WriteString(toolResultText(v.Output))
			case fantasy.FilePart:
				fmt.Fprintf(&body, "[file %s]", v.MediaType)
			}
		}
		text := body.String()
		if capChars > 0 && len(text) > capChars {
			text = truncateUTF8(text, capChars) + truncatedMarker
		}
		role := string(m.Role)
		if sm.IsSummary {
			role = "summary"
		}
		fmt.Fprintf(&b, "<%s>\n%s\n</%s>\n", role, text, role)
	}
	return b.String()
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func summaryMessage(text string, progress bool) models.StoredMessage {
	intro := historySummaryIntro
	if progress {
		intro = progressSummaryIntro
	}
	return models.StoredMessage{IsSummary: true, Message: fantasy.NewUserMessage(intro + "\n\n" + text)}
}

// compactor summarizes thread history with the summary model.
type compactor struct {
	reg   *llm.Registry
	model *llm.ModelInfo
}

// threshold returns the compaction threshold for a thread idle since last.
func threshold(m *llm.ModelInfo, last *time.Time, now time.Time) (limit, cold int) {
	cold, warm, hot := m.CompressThresholds()
	switch {
	case last == nil:
		return cold, cold
	case now.Sub(*last) <= hotWindow:
		return hot, cold
	case now.Sub(*last) <= warmWindow:
		return warm, cold
	}
	return cold, cold
}

// compact returns the compacted view, or ok=false when nothing changed
// (including when every summarization failed: the full history is kept and
// the next request retries).
func (c *compactor) compact(ctx context.Context, v []models.StoredMessage, cold int) ([]models.StoredMessage, Usage, bool) {
	plan, changed := planCompaction(v, cold)
	if !changed || c.model == nil {
		return nil, Usage{}, false
	}
	var (
		wg              sync.WaitGroup
		history, prog   string
		histErr, progEr error
		usage           Usage
		mu              sync.Mutex
	)
	addUsage := func(u Usage) {
		mu.Lock()
		usage.Add(u)
		mu.Unlock()
	}
	if len(plan.middle) > 0 {
		wg.Go(func() {
			defer captureWorkerPanic(&histErr)
			var u Usage
			history, u, histErr = c.summarize(ctx, plan.middle, nil)
			addUsage(u)
		})
	}
	if len(plan.progress) > 0 {
		wg.Go(func() {
			defer captureWorkerPanic(&progEr)
			var u Usage
			prog, u, progEr = c.summarize(ctx, plan.progress, plan.request)
			addUsage(u)
		})
	}
	wg.Wait()

	var out []models.StoredMessage
	ok := false
	if len(plan.middle) > 0 && histErr == nil && history != "" {
		out = append(out, plan.head...)
		out = append(out, summaryMessage(history, false))
		out = append(out, plan.tail...)
		ok = true
	} else {
		out = append(out, plan.head...)
		out = append(out, plan.middle...)
		out = append(out, plan.tail...)
	}
	if len(plan.progress) > 0 && progEr == nil && prog != "" {
		out = append(out, plan.request...)
		out = append(out, summaryMessage(prog, true))
		out = append(out, plan.recent...)
		ok = true
	} else {
		out = append(out, plan.request...)
		out = append(out, plan.progress...)
		out = append(out, plan.recent...)
	}
	return out, usage, ok
}

// summarize folds msgs chunk by chunk into one summary. With request, the
// messages are work steps on that request.
func (c *compactor) summarize(ctx context.Context, msgs, request []models.StoredMessage) (string, Usage, error) {
	budget := max(2048, c.model.ContextLength/2) // tokens per call
	capChars := budget                           // ~2 chars per token per message
	requestText := ""
	if request != nil {
		requestText = renderForSummary(request, budget)
	}
	var usage Usage
	summary := ""
	var chunk []models.StoredMessage
	chunkTokens := 0
	flush := func() error {
		if len(chunk) == 0 {
			return nil
		}
		if summary != "" {
			chunk = append([]models.StoredMessage{summaryMessage(summary, request != nil)}, chunk...)
		}
		text, u, err := c.call(ctx, renderForSummary(chunk, capChars), requestText)
		if err != nil {
			return err
		}
		usage.Add(u)
		summary, chunk, chunkTokens = text, nil, 0
		return nil
	}
	for _, m := range msgs {
		t := min(estimateMessages([]fantasy.Message{m.Message}), budget/2)
		if len(chunk) > 0 && chunkTokens+t > budget {
			if err := flush(); err != nil {
				return "", usage, err
			}
		}
		chunk = append(chunk, m)
		chunkTokens += t
	}
	if err := flush(); err != nil {
		return "", usage, err
	}
	return summary, usage, nil
}

func (c *compactor) call(ctx context.Context, rendered, request string) (string, Usage, error) {
	prompt := fmt.Sprintf(summaryPrompt, rendered)
	if request != "" {
		prompt = fmt.Sprintf(progressSummaryPrompt, request, rendered)
	}
	text, usage, err := c.reg.Complete(ctx, c.model, "", prompt)
	if err != nil {
		return "", Usage{}, err
	}
	if text = strings.TrimSpace(text); text == "" {
		return "", usage, fmt.Errorf("summarizer returned no text")
	}
	return text, usage, nil
}
