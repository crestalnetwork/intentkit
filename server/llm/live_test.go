package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/config"
)

// loadEnvFile sets variables from a dotenv file without overriding the
// process environment.
func loadEnvFile(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(strings.TrimPrefix(k, "export "))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if _, exists := os.LookupEnv(k); !exists {
			t.Setenv(k, v)
		}
	}
}

type weatherInput struct {
	City string `json:"city" description:"City name"`
}

// TestLiveProviders runs a two-turn tool-calling conversation against real
// providers, persisting the history as JSON between turns to prove reasoning
// metadata survives storage. Opt in with INTENTKIT_LIVE_ENV=<dotenv path>.
func TestLiveProviders(t *testing.T) {
	envFile := os.Getenv("INTENTKIT_LIVE_ENV")
	if envFile == "" {
		t.Skip("set INTENTKIT_LIVE_ENV to run live provider tests")
	}
	loadEnvFile(t, envFile)
	cfg, err := config.Load()
	require.NoError(t, err)
	catalog, err := LoadCatalog(&cfg.LLM)
	require.NoError(t, err)
	reg, err := NewRegistry(&cfg.LLM, catalog, NewHTTPClient())
	require.NoError(t, err)

	models := strings.Split(os.Getenv("INTENTKIT_LIVE_MODELS"), ",")
	if os.Getenv("INTENTKIT_LIVE_MODELS") == "" {
		models = []string{"deepseek-flash", "gemini-flash-lite", "grok", "openai/gpt-luna", "anthropic/claude-sonnet", "qwen/qwen-flash"}
	}
	for _, id := range models {
		t.Run(id, func(t *testing.T) {
			info, err := catalog.Get(id)
			if err != nil {
				t.Skipf("model not configured: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			lm, err := reg.LanguageModel(ctx, info)
			require.NoError(t, err)
			liveConversation(ctx, t, lm, info)
		})
	}
}

// liveConversation runs a two-turn tool-calling conversation on lm,
// persisting the history as JSON between turns.
func liveConversation(ctx context.Context, t *testing.T, lm fantasy.LanguageModel, info *ModelInfo) {
	t.Helper()

	calls := 0
	tool := fantasy.NewAgentTool("get_weather", "Get the current weather for a city.",
		func(_ context.Context, in weatherInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			calls++
			return fantasy.NewTextResponse("Sunny, 21C in " + in.City), nil
		})
	settings := info.CallSettings("", "live-test-"+time.Now().Format("150405.000"))
	agent := fantasy.NewAgent(lm,
		fantasy.WithSystemPrompt("You are a terse assistant. Always use tools when relevant."),
		fantasy.WithTools(tool),
	)
	res, err := agent.Stream(ctx, fantasy.AgentStreamCall{
		Prompt:          "What's the weather in Paris? Use the tool.",
		ProviderOptions: settings.ProviderOptions,
		MaxOutputTokens: settings.MaxOutputTokens,
		Headers:         settings.Headers,
		StopWhen:        []fantasy.StopCondition{fantasy.StepCountIs(5)},
	})
	require.NoError(t, err)
	assert.Positive(t, calls, "tool was called")

	// Round-trip the whole history through JSON like the store does.
	var history []fantasy.Message
	history = append(history, fantasy.NewUserMessage("What's the weather in Paris? Use the tool."))
	for _, s := range res.Steps {
		history = append(history, s.Messages...)
	}
	raw, err := json.Marshal(history)
	require.NoError(t, err)
	var restored []fantasy.Message
	require.NoError(t, json.Unmarshal(raw, &restored))

	res2, err := agent.Stream(ctx, fantasy.AgentStreamCall{
		Messages:        restored,
		Prompt:          "And in Tokyo?",
		ProviderOptions: settings.ProviderOptions,
		MaxOutputTokens: settings.MaxOutputTokens,
		Headers:         settings.Headers,
		StopWhen:        []fantasy.StopCondition{fantasy.StepCountIs(5)},
	})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, calls, 2, "second turn called the tool again")
	t.Logf("%s usage turn1=%v turn2=%v reasoning=%q text=%q", info.ID, res.TotalUsage, res2.TotalUsage,
		truncate(res.Response.Content.ReasoningText(), 80), truncate(res2.Response.Content.Text(), 120))
}

// TestLiveBYOK runs the conversation on BYOK rows with the provider keys
// found in INTENTKIT_LIVE_ENV, after checking each key. Opt in like
// TestLiveProviders.
func TestLiveBYOK(t *testing.T) {
	envFile := os.Getenv("INTENTKIT_LIVE_ENV")
	if envFile == "" {
		t.Skip("set INTENTKIT_LIVE_ENV to run live provider tests")
	}
	loadEnvFile(t, envFile)
	catalog, err := LoadCatalog(&config.LLM{})
	require.NoError(t, err)
	hc := NewHTTPClient()
	reg, err := NewRegistry(&config.LLM{}, catalog, hc)
	require.NoError(t, err)
	cases := []struct {
		env    string
		models []string
	}{
		{"OPENROUTER_API_KEY", []string{"byok:openrouter:google/gemini-flash-lite"}},
		{"AI_GATEWAY_API_KEY", []string{"byok:vercel:google/gemini-flash-lite"}},
		{"OPENAI_API_KEY", []string{"byok:openai:gpt-luna"}},
		{"ANTHROPIC_API_KEY", []string{"byok:anthropic:anthropic/claude-sonnet"}},
		{"GEMINI_API_KEY", []string{"byok:gemini:gemini-flash-lite"}},
		// One model per OpenCode Go protocol: chat, responses, anthropic.
		{"OPENCODE_GO_API_KEY", []string{"byok:opencode_go:z-ai/glm-flash", "byok:opencode_go:openai/gpt-luna", "byok:opencode_go:qwen/qwen-flash"}},
	}
	for _, c := range cases {
		key := os.Getenv(c.env)
		for _, id := range c.models {
			t.Run(id, func(t *testing.T) {
				if key == "" {
					t.Skipf("%s not set", c.env)
				}
				info, err := catalog.Get(id)
				require.NoError(t, err)
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				defer cancel()
				require.NoError(t, CheckBYOKKey(ctx, hc, info.BYOK, key))
				lm, err := reg.BYOKLanguageModel(ctx, info, key)
				require.NoError(t, err)
				liveConversation(ctx, t, lm, info)
			})
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
