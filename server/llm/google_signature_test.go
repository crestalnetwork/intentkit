package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/google"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Gemini thought signatures are binary and must replay byte for byte from
// a stored (JSON) history, or Gemini rejects the turn; jsonb also refuses a
// \u0000 escape. Upstream fantasy stored them raw (see the go.mod replace).
func TestGoogleThoughtSignatureSurvivesStoredHistory(t *testing.T) {
	wire := base64.StdEncoding.EncodeToString([]byte("\x12\x00\xff\xfe\x80sig\x00\xc3"))
	// The handler only records: assertions run on the test goroutine.
	var bodies [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, body)
		part := map[string]any{"functionCall": map[string]any{"name": "echo", "args": map[string]any{}}, "thoughtSignature": wire}
		if len(bodies)%2 == 0 { // every second request answers the tool result
			part = map[string]any{"text": "done"}
		}
		chunk, _ := json.Marshal(map[string]any{"candidates": []map[string]any{{
			"content": map[string]any{"role": "model", "parts": []map[string]any{part}}, "finishReason": "STOP",
		}}})
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: " + string(chunk) + "\r\n\r\n"))
	}))
	defer server.Close()
	p, err := google.New(google.WithVertex("p", "global"), google.WithBaseURL(server.URL), google.WithSkipAuth(true))
	require.NoError(t, err)
	lm, err := p.LanguageModel(t.Context(), "gemini-flash")
	require.NoError(t, err)

	agent := fantasy.NewAgent(lm, fantasy.WithTools(fantasy.NewAgentTool("echo", "Echo.",
		func(_ context.Context, _ struct{}, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.NewTextResponse("ok"), nil
		})))
	res, err := agent.Stream(t.Context(), fantasy.AgentStreamCall{Prompt: "hi"})
	require.NoError(t, err)

	history := []fantasy.Message{fantasy.NewUserMessage("hi")}
	for _, s := range res.Steps {
		history = append(history, s.Messages...)
	}
	raw, err := json.Marshal(history)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), `\u0000`)
	assert.NotContains(t, string(raw), `\ufffd`)
	var restored []fantasy.Message
	require.NoError(t, json.Unmarshal(raw, &restored))
	_, err = agent.Stream(t.Context(), fantasy.AgentStreamCall{Messages: restored, Prompt: "again"})
	require.NoError(t, err)

	// Requests 2 and 4 replay the signed call: from memory, then from JSON.
	require.Len(t, bodies, 4)
	for _, body := range [][]byte{bodies[1], bodies[3]} {
		var req struct {
			Contents []struct {
				Parts []map[string]any `json:"parts"`
			} `json:"contents"`
		}
		require.NoError(t, json.Unmarshal(body, &req))
		assert.Equal(t, wire, req.Contents[1].Parts[0]["thoughtSignature"])
	}
}
