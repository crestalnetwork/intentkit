package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"charm.land/fantasy"

	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tracing"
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

Use message timestamps to resolve relative dates when relevant. Preserve the resulting dates and time zones, omitting the timestamp tags themselves.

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
	// Keep each span contiguous. A failed history summary must be able to
	// restore every original message, including tool results and earlier
	// summaries, even when progress compaction succeeds independently.
	plan.middle = before
	complete := starts[:len(starts)-1]
	if len(complete) > 0 {
		last := complete[len(complete)-1]
		previous := before[last:]
		if size := estimateStored(previous); size <= cold {
			plan.tail = previous
			plan.middle = before[:last]
			// Keep the opening exchange if it fits alongside the latest
			// one. Never strip tool pairs from it to make it fit.
			if len(complete) > 1 && complete[0] == 0 {
				first := before[:complete[1]]
				if estimateStored(first)+size <= cold {
					plan.head = first
					plan.middle = before[len(first):last]
				}
			}
		}
	}
	if !worthSummarizing(plan.middle, false) {
		plan.head, plan.middle, plan.tail = before, nil, nil
	}

	// In-round compaction: a long tool loop inside the current round.
	plan.recent = current
	if estimateStored(current) > cold {
		lead := 0
		for lead < len(current) && isUserTurn(current[lead]) {
			lead++
		}
		steps := stepStarts(current, lead)
		if len(steps) > 1 {
			budget := cold / 2
			keepFrom := steps[len(steps)-1]
			kept := estimateStored(current[keepFrom:])
			for i := len(steps) - 2; i >= 0; i-- {
				kept += estimateStored(current[steps[i]:keepFrom])
				if kept > budget {
					break
				}
				keepFrom = steps[i]
			}
			if worthSummarizing(current[lead:keepFrom], true) {
				plan.request = current[:lead]
				plan.progress = current[lead:keepFrom]
				plan.recent = current[keepFrom:]
			}
		}
	}
	return plan, len(plan.middle) > 0 || len(plan.progress) > 0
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

// estimateStored estimates a span without allocating a second message slice.
func estimateStored(msgs []models.StoredMessage) int {
	total := 0
	for _, m := range msgs {
		total += estimateMessages([]fantasy.Message{m.Message})
	}
	return total
}

// Skip spans consisting entirely of summaries or too small to offset
// even the fixed introduction to a new summary.
func worthSummarizing(msgs []models.StoredMessage, progress bool) bool {
	return hasNonSummary(msgs) && estimateStored(msgs) > estimateStored([]models.StoredMessage{summaryMessage("", progress)})
}

// A longer replacement wastes context and can repeatedly trigger compaction.
func compactSpan(source []models.StoredMessage, text string, err error, progress bool) ([]models.StoredMessage, bool) {
	if err == nil && text != "" {
		replacement := []models.StoredMessage{summaryMessage(text, progress)}
		if estimateStored(replacement) < estimateStored(source) {
			return replacement, true
		}
	}
	return source, false
}

// summaryBody renders the visible parts of one message. Keep the role
// separate so even a single very large tool result can be split into
// individually tagged chunks without losing its ending.
func summaryBody(sm models.StoredMessage) (role, text string) {
	role = string(sm.Message.Role)
	if sm.IsSummary {
		role = "summary"
	}
	var body strings.Builder
	for _, p := range sm.Message.Content {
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
	return role, body.String()
}

func writeEntry(b *strings.Builder, role, text string) {
	fmt.Fprintf(b, "<%s>\n%s\n</%s>\n", role, text, role)
}

// summaryPiece uses the same approximation as estimateText, rounding up.
// Splits always land on a UTF-8 boundary.
func summaryPiece(s string, budget int) (text, rest string, tokens int) {
	units := 0
	for i, r := range s {
		n := 1
		if r >= utf8.RuneSelf {
			n = 4
		}
		if units+n > 4*budget {
			return s[:i], s[i:], (units + 3) / 4
		}
		units += n
	}
	return s, "", (units + 3) / 4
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

	middle, historyChanged := compactSpan(plan.middle, history, histErr, false)
	progress, progressChanged := compactSpan(plan.progress, prog, progEr, true)
	if !historyChanged && !progressChanged {
		return nil, usage, false
	}
	out := slices.Concat(plan.head, middle, plan.tail, plan.request, progress, plan.recent)
	return out, usage, true
}

// summarize folds msgs chunk by chunk into one summary. With request, the
// messages are work steps on that request.
func (c *compactor) summarize(ctx context.Context, msgs, request []models.StoredMessage) (string, Usage, error) {
	var req strings.Builder
	for _, m := range request {
		role, body := summaryBody(m)
		writeEntry(&req, role, body)
	}
	// Reserve space for the instructions, the current request, the
	// preceding summary and a response. Never silently truncate a source
	// message or a previous fold to make the next call fit.
	instructions := summaryPrompt
	if req.Len() > 0 {
		instructions = progressSummaryPrompt
	}
	window := c.model.ContextLength
	maxInput := window*3/4 - estimateText(instructions) - estimateText(req.String()) - 32
	budget := min(window/2, maxInput-window/10)
	var (
		usage   Usage
		summary string
		chunk   strings.Builder
		used    int
	)
	flush := func() error {
		if used == 0 {
			return nil
		}
		rendered := chunk.String()
		if summary != "" {
			var prev strings.Builder
			role, body := summaryBody(summaryMessage(summary, req.Len() > 0))
			writeEntry(&prev, role, body)
			if used+estimateText(prev.String()) > maxInput {
				return fmt.Errorf("previous summary exceeds the remaining context")
			}
			rendered = prev.String() + rendered
		}
		text, u, err := c.call(ctx, rendered, req.String())
		usage.Add(u)
		if err != nil {
			return err
		}
		summary = text
		chunk.Reset()
		used = 0
		return nil
	}
	for _, m := range msgs {
		role, body := summaryBody(m)
		overhead := 2*len(role) + 8
		if budget <= overhead {
			return "", usage, fmt.Errorf("insufficient context for summary")
		}
		for {
			piece, rest, n := summaryPiece(body, budget-overhead)
			if used+overhead+n > budget {
				if err := flush(); err != nil {
					return "", usage, err
				}
			}
			writeEntry(&chunk, role, piece)
			used += overhead + n
			if rest == "" {
				break
			}
			body = rest
		}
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
	ctx = tracing.WithPurpose(ctx, tracing.PurposeCompaction)
	text, usage, err := c.reg.Complete(ctx, c.model, "", prompt)
	if err != nil {
		return "", usage, err
	}
	if text = strings.TrimSpace(text); text == "" {
		return "", Usage{}, fmt.Errorf("summarizer returned no text")
	}
	return text, usage, nil
}
