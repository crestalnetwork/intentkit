package api

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/secrettest"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/secret"
)

// fakeOpenRouter answers OpenRouter key checks and streams a fixed reply,
// recording the key each chat request carried. Keys containing "bad" are
// rejected by the check; "broke" keys pass it but are refused (402) when
// chatting.
type fakeOpenRouter struct {
	mu        sync.Mutex
	chatAuths []string
}

func (f *fakeOpenRouter) RoundTrip(r *http.Request) (*http.Response, error) {
	auth := r.Header.Get("Authorization")
	reply := func(status int, contentType, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}},
			Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	switch {
	case r.URL.Host == "openrouter.ai" && r.URL.Path == "/api/v1/key":
		if strings.Contains(auth, "bad") {
			return reply(http.StatusUnauthorized, "application/json", `{"error":{"code":401}}`)
		}
		return reply(http.StatusOK, "application/json", `{"data":{}}`)
	case r.URL.Host == "openrouter.ai" && r.URL.Path == "/api/v1/chat/completions":
		f.mu.Lock()
		f.chatAuths = append(f.chatAuths, auth)
		f.mu.Unlock()
		if strings.Contains(auth, "broke") {
			return reply(http.StatusPaymentRequired, "application/json", `{"error":{"code":402,"message":"Insufficient credits"}}`)
		}
		return reply(http.StatusOK, "text/event-stream",
			`data: {"id":"g","object":"chat.completion.chunk","created":1,"model":"fake","choices":[{"index":0,"delta":{"role":"assistant","content":"hello from byok"},"finish_reason":null}]}`+"\n\n"+
				`data: {"id":"g","object":"chat.completion.chunk","created":1,"model":"fake","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`+"\n\n"+
				"data: [DONE]\n\n")
	}
	return reply(http.StatusNotFound, "text/plain", "unexpected request "+r.URL.String())
}

func (f *fakeOpenRouter) auths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.chatAuths...)
}

type byokProviderView struct {
	Provider   string   `json:"provider"`
	Name       string   `json:"name"`
	Configured bool     `json:"configured"`
	KeyHint    string   `json:"key_hint"`
	Models     []string `json:"models"`
	AgentCount int      `json:"agent_count"`
}

func TestBYOK(t *testing.T) {
	secrettest.Use(t, "k1")
	fake := &fakeOpenRouter{}
	ts := newTeamServerHTTP(t, &http.Client{Transport: fake})
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams", map[string]string{"id": "acme", "name": "Acme"}, nil))
	ts.setPlan("acme", models.PlanPro)
	ts.join("alice", "acme", "bob", models.RoleMember)
	const key = "sk-or-v1-good-team-key-1234"
	openrouter := func(user string) byokProviderView {
		var list []byokProviderView
		require.Equal(t, http.StatusOK, ts.as(user, http.MethodGet, "/teams/acme/byok", nil, &list))
		require.Len(t, list, 6)
		require.Equal(t, "openrouter", list[0].Provider)
		return list[0]
	}

	or := openrouter("bob")
	assert.False(t, or.Configured)
	assert.Equal(t, []string{"Fake"}, or.Models)

	// Admins set keys; the provider must not reject them.
	var e apiError
	assert.Equal(t, http.StatusForbidden, ts.as("bob", http.MethodPut, "/teams/acme/byok/openrouter", map[string]string{"api_key": key}, nil))
	assert.Equal(t, http.StatusNotFound, ts.as("alice", http.MethodPut, "/teams/acme/byok/acme-ai", map[string]string{"api_key": key}, nil))
	assert.Equal(t, http.StatusUnprocessableEntity, ts.as("alice", http.MethodPut, "/teams/acme/byok/openrouter", map[string]string{"api_key": "short"}, nil))
	assert.Equal(t, http.StatusUnprocessableEntity, ts.as("alice", http.MethodPut, "/teams/acme/byok/openrouter", map[string]string{"api_key": "sk-or-bad-key-0000"}, &e))
	assert.Equal(t, apiError{Error: "BYOKKeyRejected", Msg: "OpenRouter rejected this API key"}, e)
	assert.False(t, openrouter("alice").Configured)
	var set map[string]any
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodPut, "/teams/acme/byok/openrouter", map[string]string{"api_key": " " + key + "\n"}, &set))
	assert.Equal(t, true, set["configured"])
	assert.Equal(t, "…1234", set["key_hint"])
	assert.NotContains(t, set, "api_key")
	var stored string
	require.NoError(t, ts.db.Raw("SELECT api_key FROM team_llm_keys WHERE team_id = 'acme'").Scan(&stored).Error)
	assert.True(t, secret.IsSealed(stored), "stored encrypted")

	// The team's model list gains the BYOK rows; the platform list does not.
	var llms []map[string]any
	require.Equal(t, http.StatusOK, ts.as("bob", http.MethodGet, "/teams/acme/llms", nil, &llms))
	require.Len(t, llms, 2)
	assert.Equal(t, "fake", llms[0]["id"])
	assert.Equal(t, "byok:openrouter:fake", llms[1]["id"])
	assert.Equal(t, "openrouter", llms[1]["byok"])
	assert.Equal(t, "OpenRouter", llms[1]["provider_name"])
	require.Equal(t, http.StatusOK, ts.as("bob", http.MethodGet, "/metadata/llms", nil, &llms))
	assert.Len(t, llms, 1)

	// A BYOK agent stays private.
	require.Equal(t, http.StatusCreated, ts.as("bob", http.MethodPost, "/teams/acme/agents",
		map[string]any{"id": "mine", "name": "Mine", "model": "byok:openrouter:fake"}, nil))
	assert.Equal(t, 1, openrouter("bob").AgentCount)
	assert.Equal(t, http.StatusBadRequest, ts.as("alice", http.MethodPut, "/teams/acme/agents/mine/publish", map[string]any{}, &e))
	assert.Equal(t, "BYOKModelNotPublic", e.Error)
	assert.Equal(t, http.StatusBadRequest, ts.as("bob", http.MethodPost, "/teams/acme/agents",
		map[string]any{"id": "nope", "name": "Nope", "model": "byok:vercel:fake"}, &e))
	assert.Equal(t, "ModelNotFound", e.Error, "Vercel has no route for this model")

	// Runs use the team's key and bill nothing.
	chat := func() models.ChatMessage {
		var c models.Chat
		require.Equal(t, http.StatusOK, ts.as("bob", http.MethodPost, "/teams/acme/agents/mine/chats", nil, &c))
		var msgs []models.ChatMessage
		require.Equal(t, http.StatusOK, ts.as("bob", http.MethodPost, "/teams/acme/agents/mine/chats/"+c.ID+"/messages",
			map[string]any{"message": "hi"}, &msgs))
		require.NotEmpty(t, msgs)
		return msgs[len(msgs)-1]
	}
	m := chat()
	assert.Equal(t, models.AuthorAgent, m.AuthorType)
	assert.Equal(t, "hello from byok", m.Message)
	assert.Equal(t, []string{"Bearer " + key}, fake.auths())
	assert.Nil(t, m.CreditEventID)

	// The call shows in the team's BYOK usage instead.
	type usage struct {
		HasKeys bool             `json:"has_keys"`
		Models  []map[string]any `json:"models"`
	}
	var u usage
	require.Equal(t, http.StatusOK, ts.as("bob", http.MethodGet, "/teams/acme/usage/byok", nil, &u))
	assert.True(t, u.HasKeys)
	require.Len(t, u.Models, 1)
	assert.Equal(t, "byok:openrouter:fake", u.Models[0]["model"])
	assert.Equal(t, "Fake", u.Models[0]["name"])
	assert.Equal(t, "openrouter", u.Models[0]["provider"])
	assert.Equal(t, "OpenRouter", u.Models[0]["provider_name"])
	assert.EqualValues(t, 1, u.Models[0]["calls"])
	assert.EqualValues(t, 5, u.Models[0]["input_tokens"])
	assert.EqualValues(t, 3, u.Models[0]["output_tokens"])
	assert.Equal(t, http.StatusForbidden, ts.as("carol", http.MethodGet, "/teams/acme/usage/byok", nil, nil))

	// A key the provider refuses, then no key, end the run with a clear
	// message.
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodPut, "/teams/acme/byok/openrouter", map[string]string{"api_key": "sk-or-broke-key-5678"}, nil))
	m = chat()
	require.NotNil(t, m.ErrorType)
	assert.Equal(t, models.SysBYOKKeyRefused, *m.ErrorType)
	require.Equal(t, http.StatusNoContent, ts.as("alice", http.MethodDelete, "/teams/acme/byok/openrouter", nil, nil))
	assert.Equal(t, http.StatusNotFound, ts.as("alice", http.MethodDelete, "/teams/acme/byok/openrouter", nil, nil))
	m = chat()
	require.NotNil(t, m.ErrorType)
	assert.Equal(t, models.SysBYOKKeyMissing, *m.ErrorType)
	u = usage{}
	require.Equal(t, http.StatusOK, ts.as("bob", http.MethodGet, "/teams/acme/usage/byok", nil, &u))
	assert.False(t, u.HasKeys)
	require.Len(t, u.Models, 1, "past usage stays; failed calls add none")
	assert.EqualValues(t, 1, u.Models[0]["calls"])

	// Without the key, unrelated edits still save; choosing the model again
	// does not.
	assert.Equal(t, http.StatusOK, ts.as("bob", http.MethodPatch, "/teams/acme/agents/mine", map[string]any{"name": "Renamed"}, nil))
	assert.Equal(t, http.StatusBadRequest, ts.as("bob", http.MethodPost, "/teams/acme/agents",
		map[string]any{"id": "again", "name": "Again", "model": "byok:openrouter:fake"}, &e))
	assert.Equal(t, apiError{Error: "BYOKKeyMissing", Msg: "Add your OpenRouter key on the BYOK page to use Fake"}, e)
}
