// Package tooltest helps toolset tests run tools outside the engine.
package tooltest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"charm.land/fantasy"
	"go.uber.org/zap/zaptest"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Env returns a minimal environment; tests adjust the returned value
// (e.g. set Config.Tools keys) before calling Context.
func Env(t testing.TB) *tool.Env {
	return &tool.Env{
		Config:  &config.Config{MaxConcurrentRuns: 1, MaxSteps: 10},
		HTTP:    &http.Client{Timeout: 10 * time.Second},
		Guarded: &http.Client{Timeout: 10 * time.Second},
		Log:     zaptest.NewLogger(t),
	}
}

// Context returns a context carrying a scope for an own-team web chat.
func Context(env *tool.Env) context.Context {
	team := "team1"
	agent := &models.Agent{ID: "agent1", Model: "test", TeamID: &team}
	return tool.WithScope(context.Background(), &tool.Scope{
		Agent: agent, TeamID: team, UserID: "user1", ChatID: "chat1",
		Entrypoint: models.AuthorWeb, IsOwnTeam: true, Env: env, RunStartedAt: time.Now(),
	})
}

// Call runs t with input (any JSON-marshalable value) and returns the
// response text and whether it was an error result.
func Call(ctx context.Context, t *tool.Tool, input any) (text string, isError bool, err error) {
	b, err := json.Marshal(input)
	if err != nil {
		return "", false, err
	}
	resp, err := t.Run(ctx, fantasy.ToolCall{ID: "call1", Name: t.Name, Input: string(b)})
	if err != nil {
		return "", false, err
	}
	return resp.Content, resp.IsError, nil
}

// Result runs t and returns the full fantasy response (metadata included).
func Result(ctx context.Context, t *tool.Tool, input any) (fantasy.ToolResponse, error) {
	b, err := json.Marshal(input)
	if err != nil {
		return fantasy.ToolResponse{}, err
	}
	return t.Run(ctx, fantasy.ToolCall{ID: "call1", Name: t.Name, Input: string(b)})
}
