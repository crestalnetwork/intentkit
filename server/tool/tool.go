// Package tool defines agent tools and toolsets.
//
// Tools are process-wide, stateless values built once at startup; nothing
// per agent or per run is allocated for them. Everything a call needs about
// the conversation comes from the Scope in its context.Context, and every
// process dependency from the Env.
//
// Agents enable whole toolsets: a toolset's tools are bound together, there
// is no per-tool switch.
package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"charm.land/fantasy"
	"charm.land/fantasy/schema"
	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tracing"
)

// DisplayMessageArg is the reserved argument every tool schema carries: a
// one-line status the UI shows while the call runs. It is stripped before
// the tool runs.
const DisplayMessageArg = "display_message"

const displayMessageDescription = "One short sentence shown to the user in the chat UI while this call runs, " +
	"written in the language the user is speaking (e.g. \"Checking the latest ETH price\"). " +
	"Describe what you are doing for them; never mention internal tool names."

// DefaultPrice is the flat credit price of a tool call when a tool sets none.
var DefaultPrice = decimal.NewFromInt(1)

// Result is what a tool returns to the agent.
type Result struct {
	// Text is the content the model reads.
	Text string
	// Attachments are shown to the user with the tool message.
	Attachments []models.Attachment
	// StopTurn ends the agent turn after this call (e.g. ask the user).
	StopTurn bool
	// CostUSD is the provider cost of a metered call; it replaces the flat
	// price when set.
	CostUSD *decimal.Decimal
}

// Text returns a plain text result.
func Text(s string) Result {
	return Result{Text: s}
}

// JSON returns v rendered as compact JSON.
func JSON(v any) (Result, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return Result{}, err
	}
	return Result{Text: string(b)}, nil
}

// Spec declares a tool's identity and policy flags.
type Spec struct {
	Name        string
	Title       string
	Description string
	// Price is the flat credit price per successful call (DefaultPrice when
	// zero).
	Price decimal.Decimal
	// TeamOnly tools act with the agent's identity or assets (publishing,
	// signing, spending): they are hidden from guests of a published agent.
	TeamOnly bool
	// InteractiveOnly tools need a live user (UI cards, todo lists): they
	// are hidden from scheduled runs and sub-agent calls.
	InteractiveOnly bool
	// NeedsMemory tools are hidden when the run has no memory scope.
	NeedsMemory bool
	// Parallel tools may run concurrently with other parallel calls.
	Parallel bool
	// NoDisplayMessage omits the display_message argument.
	NoDisplayMessage bool
	// Available hides the tool when it returns false (e.g. the provider
	// key it needs is not configured). Nil means always available; the
	// toolset's own Available check still applies.
	Available func(env *Env) bool
}

// Tool is an agent tool. It implements fantasy.AgentTool.
type Tool struct {
	Spec
	info fantasy.ToolInfo
	run  func(ctx context.Context, input []byte) (Result, error)
}

// New builds a tool whose input is decoded into In. The JSON schema comes
// from In's struct tags: `json` (omitempty = optional), `description`, `enum`.
func New[In any](spec Spec, fn func(ctx context.Context, in In) (Result, error)) *Tool {
	var zero In
	s := schema.Generate(reflect.TypeOf(zero))
	return newTool(spec, s, func(ctx context.Context, input []byte) (Result, error) {
		var in In
		if len(bytes.TrimSpace(input)) > 0 {
			dec := json.NewDecoder(bytes.NewReader(input))
			if err := dec.Decode(&in); err != nil {
				return Result{}, fmt.Errorf("validation error: %w", err)
			}
		}
		return fn(ctx, in)
	})
}

// NoInput is the input of tools without arguments.
type NoInput struct{}

func newTool(spec Spec, s schema.Schema, run func(context.Context, []byte) (Result, error)) *Tool {
	if spec.Name == "" || spec.Description == "" {
		panic("tool: name and description are required")
	}
	if spec.Price.IsZero() {
		spec.Price = DefaultPrice
	}
	if s.Properties == nil {
		s.Properties = map[string]*schema.Schema{}
	}
	required := append([]string{}, s.Required...)
	if !spec.NoDisplayMessage {
		s.Properties[DisplayMessageArg] = &schema.Schema{Type: "string", Description: displayMessageDescription}
		required = append(required, DisplayMessageArg)
	}
	s.Required = required
	return &Tool{
		Spec: spec,
		info: fantasy.ToolInfo{
			Name:        spec.Name,
			Description: spec.Description,
			Parameters:  fixMapSchemas(schema.ToParameters(s)),
			Required:    required,
			Parallel:    spec.Parallel,
		},
		run: run,
	}
}

// Call identifies the tool call a context belongs to.
type Call struct {
	Name string
	ID   string
}

type callKey struct{}

// CallFrom returns the tool call running in ctx, if any.
func CallFrom(ctx context.Context) (Call, bool) {
	c, ok := ctx.Value(callKey{}).(Call)
	return c, ok
}

// fixMapSchemas rewrites fantasy's map schema ({"properties": {"*": V}})
// into standard JSON Schema ({"additionalProperties": V}); providers with
// strict property-name rules reject "*".
func fixMapSchemas(params map[string]any) map[string]any {
	var fix func(v any)
	fix = func(v any) {
		switch m := v.(type) {
		case map[string]any:
			if props, ok := m["properties"].(map[string]any); ok && len(props) == 1 {
				if val, ok := props["*"]; ok {
					delete(m, "properties")
					m["additionalProperties"] = val
				}
			}
			for _, child := range m {
				fix(child)
			}
		case []any:
			for _, child := range m {
				fix(child)
			}
		}
	}
	for _, p := range params {
		fix(p)
	}
	return params
}

// Info implements fantasy.AgentTool. The info is computed once, so concurrent
// runs sharing the tool never write to it.
func (t *Tool) Info() fantasy.ToolInfo { return t.info }

// ProviderOptions implements fantasy.AgentTool.
func (t *Tool) ProviderOptions() fantasy.ProviderOptions { return nil }

// SetProviderOptions implements fantasy.AgentTool; tools are shared, so
// per-call options are not supported.
func (t *Tool) SetProviderOptions(fantasy.ProviderOptions) {}

// Metadata travels from a tool call to the engine through the tool
// response metadata.
type Metadata struct {
	Attachments []models.Attachment `json:"attachments,omitempty"`
	CostUSD     *decimal.Decimal    `json:"cost_usd,omitempty"`
}

// Run implements fantasy.AgentTool. Tool failures are reported to the model
// as error results; only a cancelled context aborts the run.
func (t *Tool) Run(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	input := StripDisplayMessage([]byte(call.Input))
	ctx = context.WithValue(ctx, callKey{}, Call{Name: t.Name, ID: call.ID})
	ctx, end := tracing.StartTool(ctx, t.Name, string(input))
	res, err := t.run(ctx, input)
	end(res.Text, err)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fantasy.ToolResponse{}, ctxErr
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, "validation error") {
			msg = "tool error: " + msg
		}
		return fantasy.NewTextErrorResponse(msg), nil
	}
	resp := fantasy.NewTextResponse(res.Text)
	resp.StopTurn = res.StopTurn
	if len(res.Attachments) > 0 || res.CostUSD != nil {
		resp = fantasy.WithResponseMetadata(resp, Metadata{Attachments: res.Attachments, CostUSD: res.CostUSD})
	}
	return resp, nil
}

// StripDisplayMessage removes the display_message argument from a JSON
// object. Input that is not an object is returned unchanged.
func StripDisplayMessage(input []byte) []byte {
	if !bytes.Contains(input, []byte(DisplayMessageArg)) {
		return input
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(input, &m); err != nil {
		return input
	}
	delete(m, DisplayMessageArg)
	out, err := json.Marshal(m)
	if err != nil {
		return input
	}
	return out
}

// ParseArgs decodes tool call input into a map and splits off the
// display message, for recording the call.
func ParseArgs(input string) (args map[string]any, display string) {
	if err := json.Unmarshal([]byte(input), &args); err != nil || args == nil {
		return map[string]any{}, ""
	}
	if v, ok := args[DisplayMessageArg].(string); ok {
		display = v
	}
	delete(args, DisplayMessageArg)
	return args, display
}

// ErrUnavailable reports a tool that cannot run in this deployment.
var ErrUnavailable = errors.New("tool is not available")
