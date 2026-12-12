// Package config loads the server configuration from environment variables
// and mounted Docker secrets.
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/iancoleman/strcase"
	"github.com/shopspring/decimal"
)

// Config is the full server configuration.
type Config struct {
	Env     string `env:"ENV" default:"local"`
	Release string `env:"RELEASE" default:"local"`
	Debug   bool   `env:"DEBUG"`

	// HTTP listen address of the API server.
	Listen string `env:"LISTEN" default:":8000"`
	// AppBaseURL is the public URL of the web UI, used in links.
	AppBaseURL string `env:"APP_BASE_URL" default:"http://localhost:3000"`
	// APIBaseURL is the public URL of this API (behind any path prefix the
	// gateway adds), where platforms deliver webhooks.
	APIBaseURL string `env:"API_BASE_URL"`

	DB    DB
	Redis Redis
	S3    S3

	// MaxConcurrentRuns caps agent runs executing at the same time in this
	// process. Runs beyond the cap wait for a slot instead of piling up
	// goroutines and open provider streams.
	MaxConcurrentRuns int `env:"MAX_CONCURRENT_RUNS" default:"512"`
	// MaxSteps caps model calls in a single agent run.
	MaxSteps int `env:"MAX_STEPS" default:"200"`

	// SchedulerEnabled runs scheduled tasks and maintenance jobs in this
	// instance (safe on every instance; turn off to dedicate instances).
	SchedulerEnabled bool `env:"SCHEDULER_ENABLED" default:"true"`

	PaymentEnabled bool   `env:"PAYMENT_ENABLED"`
	HourlyBudget   string `env:"HOURLY_BUDGET"`

	// EncryptionKeys encrypts the credentials stored in the database (see
	// package secret); also read from the Docker secret encryption_keys.
	// Losing it loses every wallet key: keep a copy outside the server.
	EncryptionKeys string `env:"ENCRYPTION_KEYS"`

	SystemPrompt    string `env:"SYSTEM_PROMPT"`
	IntentkitPrompt string `env:"INTENTKIT_PROMPT"`
	// Deployment-wide additions to the Telegram and WeChat entrypoint rules.
	TelegramPrompt string `env:"TG_SYSTEM_PROMPT"`
	WechatPrompt   string `env:"WECHAT_SYSTEM_PROMPT"`

	LLM      LLM
	Tools    ToolKeys
	Auth     Auth
	Channels Channels

	OTLPEndpoint   string `env:"OTEL_EXPORTER_OTLP_ENDPOINT"`
	OTELService    string `env:"OTEL_SERVICE_NAME" default:"intentkit"`
	CaptureContent bool   `env:"OTEL_CAPTURE_CONTENT"`
	LogfireToken   string `env:"LOGFIRE_TOKEN"`

	Alert Alert
}

// DB is the PostgreSQL configuration.
type DB struct {
	Host        string `env:"DB_HOST" default:"localhost"`
	Port        string `env:"DB_PORT" default:"5432"`
	Username    string `env:"DB_USERNAME" default:"postgres"`
	Password    string `env:"DB_PASSWORD"`
	Name        string `env:"DB_NAME" default:"intentkit"`
	AutoMigrate bool   `env:"DB_AUTO_MIGRATE" default:"true"`
	// MaxConns is the connection pool size. Agent runs hold a connection only
	// for single statements, never across a model call, so a small pool
	// serves many concurrent runs.
	MaxConns int    `env:"DB_POOL_SIZE" default:"20"`
	SSLMode  string `env:"DB_SSL_MODE" default:"disable"`
}

// DSN returns the PostgreSQL connection string.
func (d DB) DSN() string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(d.Username, d.Password),
		Host:     net.JoinHostPort(d.Host, d.Port),
		Path:     "/" + d.Name,
		RawQuery: "sslmode=" + url.QueryEscape(d.SSLMode),
	}
	return u.String()
}

// Redis is the Redis configuration. Without a host a single instance runs
// with process-local locks, cancels and rate limits.
type Redis struct {
	Host     string `env:"REDIS_HOST"`
	Port     string `env:"REDIS_PORT" default:"6379"`
	DB       int    `env:"REDIS_DB" default:"0"`
	Password string `env:"REDIS_PASSWORD"`
	SSL      bool   `env:"REDIS_SSL"`
}

// Addr returns host:port.
func (r Redis) Addr() string {
	return net.JoinHostPort(r.Host, r.Port)
}

// S3 is the object storage configuration.
type S3 struct {
	Bootstrap       bool   `env:"AWS_S3_BOOTSTRAP"`
	Bucket          string `env:"AWS_S3_BUCKET"`
	CDNURL          string `env:"AWS_S3_CDN_URL"`
	EndpointURL     string `env:"AWS_S3_ENDPOINT_URL"`
	Region          string `env:"AWS_S3_REGION_NAME"`
	AccessKeyID     string `env:"AWS_S3_ACCESS_KEY_ID"`
	SecretAccessKey string `env:"AWS_S3_SECRET_ACCESS_KEY"`
}

// Enabled reports whether object storage is configured.
func (s S3) Enabled() bool {
	return s.Bucket != "" && s.CDNURL != ""
}

// LLM holds the model provider credentials.
type LLM struct {
	OpenAIAPIKey     string `env:"OPENAI_API_KEY"`
	GoogleAPIKey     string `env:"GOOGLE_API_KEY"`
	GoogleUseVertex  bool   `env:"GOOGLE_GENAI_USE_VERTEXAI"`
	GoogleProject    string `env:"GOOGLE_CLOUD_PROJECT"`
	GoogleLocation   string `env:"GOOGLE_CLOUD_LOCATION" default:"global"`
	DeepSeekAPIKey   string `env:"DEEPSEEK_API_KEY"`
	XAIAPIKey        string `env:"XAI_API_KEY"`
	OpenRouterAPIKey string `env:"OPENROUTER_API_KEY"`
	MiniMaxAPIKey    string `env:"MINIMAX_PLAN_API_KEY"`
	MiMoAPIKey       string `env:"MIMO_PLAN_API_KEY"`
	OllamaBaseURL    string `env:"OLLAMA_BASE_URL"`

	OpenAICompatibleAPIKey    string `env:"OPENAI_COMPATIBLE_API_KEY"`
	OpenAICompatibleProvider  string `env:"OPENAI_COMPATIBLE_PROVIDER" default:"OpenAI Compatible"`
	OpenAICompatibleBaseURL   string `env:"OPENAI_COMPATIBLE_BASE_URL"`
	OpenAICompatibleModel     string `env:"OPENAI_COMPATIBLE_MODEL"`
	OpenAICompatibleModelLite string `env:"OPENAI_COMPATIBLE_MODEL_LITE"`

	AnthropicCompatibleAPIKey    string `env:"ANTHROPIC_COMPATIBLE_API_KEY"`
	AnthropicCompatibleProvider  string `env:"ANTHROPIC_COMPATIBLE_PROVIDER" default:"Anthropic Compatible"`
	AnthropicCompatibleBaseURL   string `env:"ANTHROPIC_COMPATIBLE_BASE_URL"`
	AnthropicCompatibleModel     string `env:"ANTHROPIC_COMPATIBLE_MODEL"`
	AnthropicCompatibleModelLite string `env:"ANTHROPIC_COMPATIBLE_MODEL_LITE"`
}

// ToolKeys holds platform API keys used by toolsets. A toolset whose key is
// missing reports itself unavailable instead of failing at call time.
type ToolKeys struct {
	Aixbt          string `env:"AIXBT_API_KEY"`
	Allora         string `env:"ALLORA_API_KEY"`
	Carv           string `env:"CARV_API_KEY"`
	CloudflareAcct string `env:"CLOUDFLARE_ACCOUNT_ID"`
	CloudflareTok  string `env:"CLOUDFLARE_API_TOKEN"`
	CoinGecko      string `env:"COINGECKO_API_KEY"`
	Composio       string `env:"COMPOSIO_API_KEY"`
	ComposioURL    string `env:"COMPOSIO_BASE_URL" default:"https://backend.composio.dev"`
	CookieFun      string `env:"COOKIEFUN_API_KEY"`
	CryptoCompare  string `env:"CRYPTOCOMPARE_API_KEY"`
	CryptoPanic    string `env:"CRYPTOPANIC_API_KEY"`
	DappLooker     string `env:"DAPPLOOKER_API_KEY"`
	Dune           string `env:"DUNE_API_KEY"`
	Elfa           string `env:"ELFA_API_KEY"`
	// Pyth authenticates Hermes price reads (bearer token).
	Pyth           string `env:"PYTH_API_KEY"`
	Enso           string `env:"ENSO_API_TOKEN"`
	Firecrawl      string `env:"FIRECRAWL_API_KEY"`
	Infura         string `env:"INFURA_API_KEY"`
	Jina           string `env:"JINA_API_KEY"`
	Moralis        string `env:"MORALIS_API_KEY"`
	OpenSea        string `env:"OPENSEA_API_KEY"`
	QuickNode      string `env:"QUICKNODE_API_KEY"`
	Tavily         string `env:"TAVILY_API_KEY"`
	Venice         string `env:"VENICE_API_KEY"`
	CDPAPIKeyID    string `env:"CDP_API_KEY_ID"`
	CDPAPIKeySec   string `env:"CDP_API_KEY_SECRET"`
	CDPWalletSec   string `env:"CDP_WALLET_SECRET"`
	PrivyAppID     string `env:"PRIVY_APP_ID"`
	PrivyAppSecret string `env:"PRIVY_APP_SECRET"`
	PrivyBaseURL   string `env:"PRIVY_BASE_URL" default:"https://api.privy.io/v1"`
	PrivyAuthKeys  string `env:"PRIVY_AUTHORIZATION_KEYS"`
	SafeAPIKey     string `env:"SAFE_API_KEY"`
	// PrivyAuthKey is the single-key spelling of PRIVY_AUTHORIZATION_KEYS,
	// read when the plural is unset.
	PrivyAuthKey string `env:"PRIVY_AUTHORIZATION_KEY"`
	// MasterWalletKey is the hex private key of the platform wallet that
	// pays gas for Safe deployments and relayed Safe transactions.
	MasterWalletKey string `env:"MASTER_WALLET_PRIVATE_KEY"`
}

// Auth holds the API authentication configuration.
type Auth struct {
	SupabaseURL       string `env:"SUPABASE_URL"`
	SupabaseJWKSURL   string `env:"SUPABASE_JWKS_URL"`
	SupabaseJWTSecret string `env:"SUPABASE_JWT_SIGNING_KEY"`
	// SupabaseServiceRoleKey calls the Supabase admin API (user profile
	// and linked identity sync).
	SupabaseServiceRoleKey string `env:"SUPABASE_SERVICE_ROLE_KEY"`
}

// Channels configures the team lead's IM channels (pushes, shared bots and
// the Slack/Lark install flows).
type Channels struct {
	// WechatBaseURL replaces AppBaseURL in links pushed to WeChat (a CDN
	// domain WeChat does not block).
	WechatBaseURL string `env:"WECHAT_BASE_URL"`
	// TelegramTeamBotToken is the shared official team bot. Without it,
	// team channels run each team's own bot (local deployments).
	TelegramTeamBotToken string `env:"TELEGRAM_TEAM_BOT_TOKEN"`
	// TelegramTeamBotUsername is the shared official team bot, used for the
	// t.me deep link that binds a group to a team.
	TelegramTeamBotUsername string `env:"TELEGRAM_TEAM_BOT_USERNAME"`
	// TelegramMode is how bots receive updates: webhook (needs an https
	// API_BASE_URL), polling, or auto (webhook when API_BASE_URL is https).
	TelegramMode string `env:"TELEGRAM_MODE" default:"auto"`
	// OAuthStateSecret signs the OAuth state of Slack/Lark installs.
	OAuthStateSecret  string `env:"OAUTH_STATE_SECRET"`
	SlackClientID     string `env:"SLACK_CLIENT_ID"`
	SlackClientSecret string `env:"SLACK_CLIENT_SECRET"`
	// SlackSigningSecret verifies the app's events and interactions (at
	// API_BASE_URL/slack/events and /slack/interactions).
	SlackSigningSecret string `env:"SLACK_SIGNING_SECRET"`
	SlackOAuthScopes   string `env:"SLACK_OAUTH_SCOPES" default:"chat:write,channels:history,groups:history,im:history,app_mentions:read,files:read,files:write,users:read"`
	// The Lark/Feishu ISV app: its events arrive at API_BASE_URL/lark/events,
	// verified by the token (and with an encrypt key, encrypted and signed).
	LarkAppID             string `env:"LARK_APP_ID"`
	LarkAppSecret         string `env:"LARK_APP_SECRET"`
	LarkEncryptKey        string `env:"LARK_ENCRYPT_KEY"`
	LarkVerificationToken string `env:"LARK_VERIFICATION_TOKEN"`
	// LarkDomain is feishu (open.feishu.cn) or lark (open.larksuite.com).
	LarkDomain string `env:"LARK_DOMAIN" default:"feishu"`
}

// SlackConfigured reports whether the Slack app can be served: installs
// need the client credentials, events the signing secret, and an install
// that could not receive events would be useless, so all gate both.
func (c Channels) SlackConfigured() bool {
	return c.SlackClientID != "" && c.SlackClientSecret != "" && c.SlackSigningSecret != ""
}

// LarkConfigured reports whether the Lark app can be served: installs,
// events and replies all need its credentials and the verification token.
func (c Channels) LarkConfigured() bool {
	return c.LarkAppID != "" && c.LarkAppSecret != "" && c.LarkVerificationToken != ""
}

// LarkHost is the open platform host of LarkDomain (Feishu by default).
func (c Channels) LarkHost() string {
	if c.LarkDomain == "lark" {
		return "https://open.larksuite.com"
	}
	return "https://open.feishu.cn"
}

// OAuthRedirectURI is the SPA's OAuth landing page shared by Slack and Lark.
func (c *Config) OAuthRedirectURI() string {
	return strings.TrimRight(c.AppBaseURL, "/") + "/oauth/callback"
}

// Load reads the configuration from the environment.
func Load() (*Config, error) {
	return loadConfig("/run/secrets")
}

func loadConfig(secretDir string) (*Config, error) {
	var c Config
	if err := loadFields(reflect.ValueOf(&c).Elem(), secretDir, ""); err != nil {
		return nil, err
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Read each value once. Docker secrets retain their original nested names
// (e.g. db_auto_migrate) and take precedence over nonempty env and defaults.
func loadFields(v reflect.Value, secretDir, prefix string) error {
	for i := range v.NumField() {
		field, spec := v.Field(i), v.Type().Field(i)
		secretName := prefix + strcase.ToSnake(spec.Name)
		if field.Kind() == reflect.Struct {
			if err := loadFields(field, secretDir, secretName+"_"); err != nil {
				return err
			}
			continue
		}
		key := spec.Tag.Get("env")
		raw := os.Getenv(key)
		data, err := os.ReadFile(filepath.Join(secretDir, secretName))
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("read secret for %s: %w", key, err)
		}
		if secret := strings.TrimSpace(string(data)); secret != "" {
			raw = secret
		}
		if raw == "" {
			raw = spec.Tag.Get("default")
		}
		value := cleanValue(raw)
		switch field.Kind() {
		case reflect.String:
			field.SetString(value)
		case reflect.Int:
			if value == "" {
				continue
			}
			n, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("%s must be an integer", key)
			}
			field.SetInt(int64(n))
		case reflect.Bool:
			switch strings.ToLower(value) {
			case "", "0", "f", "false", "no", "off":
				field.SetBool(false)
			case "1", "t", "true", "yes", "on":
				field.SetBool(true)
			default:
				return fmt.Errorf("%s must be a boolean", key)
			}
		default:
			return fmt.Errorf("unsupported setting %s", key)
		}
	}
	return nil
}

func cleanValue(v string) string {
	if len(v) >= 2 && v[0] == v[len(v)-1] && (v[0] == '"' || v[0] == '\'') {
		v = v[1 : len(v)-1]
	}
	return strings.ReplaceAll(v, `\n`, "\n")
}

func (c *Config) validate() error {
	if c.MaxConcurrentRuns < 1 {
		return fmt.Errorf("MAX_CONCURRENT_RUNS must be positive")
	}
	if c.MaxSteps < 1 {
		return fmt.Errorf("MAX_STEPS must be positive")
	}
	if _, err := c.HourlyBudgetDecimal(); err != nil {
		return fmt.Errorf("HOURLY_BUDGET: %w", err)
	}
	switch c.Channels.TelegramMode {
	case "auto", "polling":
	case "webhook":
		if !strings.HasPrefix(c.APIBaseURL, "https://") {
			return fmt.Errorf("TELEGRAM_MODE=webhook needs an https API_BASE_URL")
		}
	default:
		return fmt.Errorf("TELEGRAM_MODE must be auto, webhook or polling")
	}
	return nil
}

// TelegramWebhooks reports whether Telegram bots receive updates by
// webhook under APIBaseURL (else they poll).
func (c *Config) TelegramWebhooks() bool {
	return c.Channels.TelegramMode != "polling" && strings.HasPrefix(c.APIBaseURL, "https://")
}

// HourlyBudgetDecimal returns the hourly credit budget per agent, or nil when
// unlimited.
func (c *Config) HourlyBudgetDecimal() (*decimal.Decimal, error) {
	if c.HourlyBudget == "" {
		return nil, nil
	}
	d, err := decimal.NewFromString(c.HourlyBudget)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// Alert routes operational alerts to Telegram, Slack or the log.
type Alert struct {
	TelegramBotToken string `env:"TG_ALERT_BOT_TOKEN"`
	TelegramChatID   string `env:"TG_ALERT_CHAT_ID"`
	SlackToken       string `env:"SLACK_ALERT_TOKEN"`
	SlackChannel     string `env:"SLACK_ALERT_CHANNEL"`
}
