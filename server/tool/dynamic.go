package tool

import (
	"context"
	"maps"
	"slices"

	"charm.land/fantasy"
)

// NewDynamic builds a tool whose JSON schema is given as data instead of a
// Go type: params are the schema's properties and required its required
// names (tools discovered from remote MCP servers). The schema is used as
// is: it is standard JSON Schema, not fantasy's generated form. run
// receives the raw JSON input with display_message already stripped.
// params and required are copied shallowly; nested schemas are shared and
// must not be modified afterwards.
func NewDynamic(spec Spec, params map[string]any, required []string, run func(ctx context.Context, input []byte) (Result, error)) *Tool {
	if spec.Name == "" || spec.Description == "" {
		panic("tool: name and description are required")
	}
	if spec.Price.IsZero() {
		spec.Price = DefaultPrice
	}
	p := make(map[string]any, len(params)+1)
	maps.Copy(p, params)
	req := slices.Clone(required)
	if !spec.NoDisplayMessage {
		p[DisplayMessageArg] = map[string]any{"type": "string", "description": displayMessageDescription}
		req = append(req, DisplayMessageArg)
	}
	return &Tool{
		Spec: spec,
		info: fantasy.ToolInfo{
			Name:        spec.Name,
			Description: spec.Description,
			Parameters:  p,
			Required:    req,
			Parallel:    spec.Parallel,
		},
		run: run,
	}
}
