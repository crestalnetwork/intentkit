package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// ToolOptions shape the agent tools built from a server's tools.
type ToolOptions struct {
	// Prefix is prepended to the remote names ("mcp_coingecko_").
	Prefix string
	// Spec is the template of every tool (price, policy flags); Name and
	// Description come from the remote tool. Parallel is also set for
	// tools the server marks read-only.
	Spec tool.Spec
	// OnFailure, when set, sees call failures below the JSON-RPC layer
	// (transport, session), e.g. to drop a cached session; errors the
	// server or the tool reported are not passed.
	OnFailure func(err error)
}

// maxToolName is the longest tool name every provider accepts.
const maxToolName = 64

// BuildTools turns discovered tools into agent tools calling ep through c.
// The input schema is passed through after normalization; arguments are
// forwarded as JSON without re-encoding.
func (c *Client) BuildTools(ep Endpoint, infos []ToolInfo, o ToolOptions) []*tool.Tool {
	ep.id = ep.key() // hashed once, not per call
	out := make([]*tool.Tool, 0, len(infos))
	seen := map[string]bool{}
	for _, info := range infos {
		name := toolName(o.Prefix + info.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		spec := o.Spec
		spec.Name = name
		spec.Description = info.Description
		if spec.Description == "" {
			spec.Description = "MCP tool: " + name
		}
		spec.Parallel = spec.Parallel || info.ReadOnly
		props, required := convertSchema(info.InputSchema)
		remote := info.Name
		out = append(out, tool.NewDynamic(spec, props, required, func(ctx context.Context, input []byte) (tool.Result, error) {
			args, err := decodeArgs(input)
			if err != nil {
				return tool.Result{}, err
			}
			text, err := c.CallTool(ctx, ep, remote, args)
			if err != nil {
				var toolErr *ToolError
				if o.OnFailure != nil && ctx.Err() == nil && !errors.As(err, &toolErr) && isSessionFailure(err) {
					o.OnFailure(err)
				}
				return tool.Result{}, err
			}
			return tool.Text(text), nil
		}))
	}
	return out
}

// toolName maps a remote name to the characters every provider accepts
// ([A-Za-z0-9_-], at most 64).
func toolName(s string) string {
	b := []byte(s)
	for i, ch := range b {
		ok := ch == '_' || ch == '-' || ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z'
		if !ok {
			b[i] = '_'
		}
	}
	if len(b) > maxToolName {
		b = b[:maxToolName]
	}
	return string(b)
}

// decodeArgs parses the model's arguments into an object, dropping null
// values: an omitted optional argument takes the server's default, while a
// null often fails its validation.
func decodeArgs(input []byte) (map[string]json.RawMessage, error) {
	args := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(input)) == 0 {
		return args, nil
	}
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, fmt.Errorf("validation error: arguments must be a JSON object: %w", err)
	}
	maps.DeleteFunc(args, func(_ string, v json.RawMessage) bool {
		return bytes.Equal(bytes.TrimSpace(v), []byte("null"))
	})
	return args, nil
}

const (
	// maxSchemaDepth bounds the nesting of a converted schema.
	maxSchemaDepth = 32
	// maxRefDepth bounds nested $ref inlining: recursive definitions would
	// otherwise grow exponentially.
	maxRefDepth = 4
)

// convertSchema returns the properties and required names of an object
// schema, normalized for the providers' function-calling dialects: local
// $refs are inlined (their $defs are not sent), nullable unions collapse
// to their non-null type, and arrays always declare items.
func convertSchema(in map[string]any) (map[string]any, []string) {
	defs, _ := in["$defs"].(map[string]any)
	if defs == nil {
		defs, _ = in["definitions"].(map[string]any)
	}
	n := normalizer{defs: defs}
	props := map[string]any{}
	if raw, ok := in["properties"].(map[string]any); ok {
		for name, p := range raw {
			props[name] = n.walk(p, 0, 0)
		}
	}
	var required []string
	if raw, ok := in["required"].([]any); ok {
		for _, r := range raw {
			if name, ok := r.(string); ok {
				if _, known := props[name]; known {
					required = append(required, name)
				}
			}
		}
	}
	return props, required
}

type normalizer struct {
	defs map[string]any
}

// walk returns a normalized copy of a schema node; the input (shared with
// the tool list cache) is never modified. refs counts the $refs inlined on
// the way down.
func (n normalizer) walk(v any, depth, refs int) any {
	switch t := v.(type) {
	case map[string]any:
		if depth > maxSchemaDepth {
			return map[string]any{"type": "object"}
		}
		if ref, ok := t["$ref"].(string); ok {
			def := n.resolve(ref)
			if def == nil || refs >= maxRefDepth {
				return map[string]any{"type": "object"}
			}
			merged := maps.Clone(def)
			for k, val := range t {
				if k != "$ref" {
					merged[k] = val
				}
			}
			return n.walk(merged, depth+1, refs+1)
		}
		m := make(map[string]any, len(t))
		for k, val := range t {
			switch k {
			case "$defs", "definitions", "$schema", "$id", "$comment":
				continue
			case "enum", "const", "default", "examples":
				m[k] = val // data, not schemas
				continue
			case "properties", "patternProperties":
				// Keys are property names, values schemas.
				if props, ok := val.(map[string]any); ok {
					pm := make(map[string]any, len(props))
					for name, p := range props {
						pm[name] = n.walk(p, depth+1, refs)
					}
					m[k] = pm
					continue
				}
			}
			m[k] = n.walk(val, depth+1, refs)
		}
		collapseNullable(m)
		if m["type"] == "array" {
			if _, ok := m["items"]; !ok {
				m["items"] = map[string]any{"type": "string"}
			}
		}
		return m
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = n.walk(val, depth+1, refs)
		}
		return out
	default:
		return v
	}
}

// resolve finds a local definition ("#/$defs/X" or "#/definitions/X").
func (n normalizer) resolve(ref string) map[string]any {
	for _, prefix := range []string{"#/$defs/", "#/definitions/"} {
		if name, ok := strings.CutPrefix(ref, prefix); ok {
			def, _ := n.defs[name].(map[string]any)
			return def
		}
	}
	return nil
}

// collapseNullable rewrites the nullable forms pydantic and friends emit
// ({"anyOf": [X, {"type": "null"}]}, {"type": ["X", "null"]}) to X, which
// every provider understands; the argument stays optional unless
// required.
func collapseNullable(m map[string]any) {
	if types, ok := m["type"].([]any); ok {
		var kept []any
		for _, t := range types {
			if t != "null" {
				kept = append(kept, t)
			}
		}
		if len(kept) == 1 {
			m["type"] = kept[0]
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		variants, ok := m[key].([]any)
		if !ok {
			continue
		}
		var kept []any
		for _, v := range variants {
			if vm, ok := v.(map[string]any); ok && vm["type"] == "null" && len(vm) == 1 {
				continue
			}
			kept = append(kept, v)
		}
		if len(kept) != 1 || len(kept) == len(variants) {
			continue
		}
		only, ok := kept[0].(map[string]any)
		if !ok {
			continue
		}
		delete(m, key)
		for k, val := range only {
			if _, has := m[k]; !has {
				m[k] = val
			}
		}
	}
}
