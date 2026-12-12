package lead

import (
	"context"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/content"
	"github.com/crestalnetwork/intentkit/server/internal/secrettest"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/secret"
	"github.com/crestalnetwork/intentkit/server/teams"
)

func TestSetChannelAndDefaults(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addTeam(t, "t1", "u1")

	_, err := SetChannel(ctx, f.db, "t1", models.ChannelWechat, map[string]any{"bot_token": "x"}, "u1")
	assert.Equal(t, "InvalidChannelConfig", errKey(err))
	_, err = SetChannel(ctx, f.db, "t1", "fax", map[string]any{}, "u1")
	assert.Equal(t, "InvalidChannelConfig", errKey(err))

	ch, err := SetChannel(ctx, f.db, "t1", models.ChannelTelegram, map[string]any{"token": "123:abc"}, "u1")
	require.NoError(t, err)
	assert.True(t, ch.Enabled)
	assert.Equal(t, "123:abc", ch.ConfigString("token"))
	d, err := teams.GetDefaultChannel(ctx, f.db, "t1")
	require.NoError(t, err)
	assert.Equal(t, models.ChannelTelegram, *d.DefaultChannel, "the first channel becomes the default")
	assert.Nil(t, d.DefaultChannelChatID)

	st, err := GetTelegramStatus(ctx, f.db, "t1")
	require.NoError(t, err)
	assert.Equal(t, "pending", *st.Status)
	assert.Len(t, *st.VerificationCode, 4)
	assert.Empty(t, st.Whitelist)

	// The bot verifies chats; the whitelist then loses one entry.
	require.NoError(t, f.db.Exec(`UPDATE team_channel_data SET data = jsonb_set(data, '{whitelist}',
		'[{"chat_id":"1","verified_at":"now"},{"chat_id":"2","chat_name":"ops","verified_at":"now"}]') WHERE team_id = 't1'`).Error)
	require.NoError(t, RemoveTelegramWhitelist(ctx, f.db, "t1", "1"))
	st, err = GetTelegramStatus(ctx, f.db, "t1")
	require.NoError(t, err)
	require.Len(t, st.Whitelist, 1)
	assert.Equal(t, "ops", *st.Whitelist[0].ChatName)

	assert.Error(t, teams.SetDefaultChannel(ctx, f.db, "t1", models.ChannelSlack))
	assert.Equal(t, "InvalidPushChannel", errKey(SetPushChannel(ctx, f.db, "t1", models.ChannelSlack, "C1")))
	require.NoError(t, SetPushChannel(ctx, f.db, "t1", models.ChannelTelegram, "42"))
	full, err := DefaultChannelChatID(ctx, f.db, "t1")
	require.NoError(t, err)
	assert.Equal(t, "tg_team:t1:42", full)

	list, err := ListChannels(ctx, f.db, "t1")
	require.NoError(t, err)
	assert.Len(t, list, 1)
	require.NoError(t, RemoveChannel(ctx, f.db, "t1", models.ChannelTelegram))
	list, err = ListChannels(ctx, f.db, "t1")
	require.NoError(t, err)
	assert.Empty(t, list)
	st, err = GetTelegramStatus(ctx, f.db, "t1")
	require.NoError(t, err)
	assert.Nil(t, st.Status, "runtime data goes with the channel")
}

func TestBindTokenAndChatBinding(t *testing.T) {
	secrettest.Use(t, "k1")
	f := newFixture(t)
	ctx := context.Background()
	f.addTeam(t, "t1", "u1")

	token, err := EnsureBindToken(ctx, f.db, "t1", models.ChannelTelegram, "u1")
	require.NoError(t, err)
	assert.Len(t, token, 16)
	again, err := EnsureBindToken(ctx, f.db, "t1", models.ChannelTelegram, "u1")
	require.NoError(t, err)
	assert.Equal(t, token, again, "the bind link stays stable")
	// Stored sealed, matched by a hash migration 00012 computes alike.
	var stored struct{ Token, Hash, SQLHash string }
	require.NoError(t, f.db.Raw(`SELECT config->>'bind_token' AS token, config->>'bind_token_sha256' AS hash,
		encode(sha256(convert_to(?, 'UTF8')), 'hex') AS sql_hash FROM team_channels WHERE team_id = 't1'`, token).
		Scan(&stored).Error)
	assert.True(t, secret.IsSealed(stored.Token))
	assert.Equal(t, stored.SQLHash, stored.Hash)

	_, ok, err := BindChannelChat(ctx, f.db, models.ChannelTelegram, "-100", nil, "wrong")
	require.NoError(t, err)
	assert.False(t, ok)

	team, ok, err := BindChannelChat(ctx, f.db, models.ChannelTelegram, "-100", new("Group A"), token)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "t1", team)
	_, ok, err = BindChannelChat(ctx, f.db, models.ChannelTelegram, "-200", nil, token)
	require.NoError(t, err)
	require.True(t, ok)
	d, err := teams.GetDefaultChannel(ctx, f.db, "t1")
	require.NoError(t, err)
	assert.Equal(t, "-100", *d.DefaultChannelChatID, "only the first bound chat becomes the push target")

	set, err := SetPushChannelIfEmpty(ctx, f.db, "t1", models.ChannelTelegram, "-300")
	require.NoError(t, err)
	assert.False(t, set)

	chats, err := ListChannelChats(ctx, f.db, "t1", models.ChannelTelegram)
	require.NoError(t, err)
	require.Len(t, chats, 2)
	assert.Equal(t, "Group A", *chats[0].ChatName)

	f.addTeam(t, "t2", "u2")
	require.NoError(t, UnbindChannelChat(ctx, f.db, "t2", models.ChannelTelegram, "-100"))
	chats, err = ListChannelChats(ctx, f.db, "t1", models.ChannelTelegram)
	require.NoError(t, err)
	assert.Len(t, chats, 2, "a team cannot unbind another team's chat")
	require.NoError(t, UnbindChannelChat(ctx, f.db, "t1", models.ChannelTelegram, "-100"))
	chats, err = ListChannelChats(ctx, f.db, "t1", models.ChannelTelegram)
	require.NoError(t, err)
	assert.Len(t, chats, 1)

	require.NoError(t, UpsertChannelConfig(ctx, f.db, "t1", models.ChannelSlack, map[string]any{"workspace_id": "W1", "bot_token": "xoxb"}, "u1"))
	require.NoError(t, UpsertChannelConfig(ctx, f.db, "t1", models.ChannelSlack, map[string]any{"workspace_id": "W1", "bot_token": "xoxb-2"}, "u9"))
	ch, err := getChannel(ctx, f.db, "t1", models.ChannelSlack, false)
	require.NoError(t, err)
	assert.Equal(t, "xoxb-2", ch.ConfigString("bot_token"))
	assert.Equal(t, "u1", ch.CreatedBy, "a re-install keeps the original creator")
}

// stubPusher records pushes and answers with err.
type stubPusher struct {
	texts []string
	err   error
}

func (p *stubPusher) Push(_ context.Context, ch *models.TeamChannel, chatID, text string) (bool, error) {
	if p.err != nil {
		return false, p.err
	}
	p.texts = append(p.texts, ch.ChannelType+"/"+chatID+": "+text)
	return true, nil
}

func TestPushRecordsMessage(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addTeam(t, "t1", "u1")
	p := &stubPusher{}
	f.lead.RegisterPusher(models.ChannelWechat, p)

	assert.False(t, f.lead.PushToTeam(ctx, "t1", "hi"), "no push target")

	_, err := SetChannel(ctx, f.db, "t1", models.ChannelWechat, map[string]any{
		"bot_token": "tok", "baseurl": "https://ilink.example", "ilink_bot_id": "bot1", "user_id": "wx-owner"}, "u1")
	require.NoError(t, err)
	require.NoError(t, SetPushChannel(ctx, f.db, "t1", models.ChannelWechat, "wx-user"))

	chatID := "wx_team:t1:wx-user"
	// An existing model context receives the pushed message too.
	require.NoError(t, models.AppendThread(ctx, f.db, "team-t1", chatID, fantasy.NewUserMessage("hello")))

	require.True(t, f.lead.PushToTeam(ctx, "t1", "news"))
	assert.Equal(t, []string{"wechat/wx-user: news"}, p.texts)
	page, err := models.ListChatMessages(ctx, f.db, "team-t1", chatID, "", 10)
	require.NoError(t, err)
	require.Len(t, page.Data, 1)
	assert.Equal(t, models.AuthorAgent, page.Data[0].AuthorType)
	assert.Equal(t, models.AuthorWechat, *page.Data[0].ThreadType)
	thread, err := models.LoadThread(ctx, f.db, "team-t1", chatID)
	require.NoError(t, err)
	require.Len(t, thread, 2)
	assert.Equal(t, fantasy.MessageRoleAssistant, thread[1].Message.Role)

	// A closed reply window is not an error and records nothing.
	p.err = ErrWindowClosed
	assert.False(t, f.lead.PushToTeam(ctx, "t1", "late"))
	page, err = models.ListChatMessages(ctx, f.db, "team-t1", chatID, "", 10)
	require.NoError(t, err)
	assert.Len(t, page.Data, 1)
}

func TestPushActivity(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addTeam(t, "t1", "u1")
	p := &stubPusher{}
	f.lead.RegisterPusher(models.ChannelLark, p)
	require.NoError(t, UpsertChannelConfig(ctx, f.db, "t1", models.ChannelLark, map[string]any{"tenant_key": "tk"}, "u1"))
	require.NoError(t, SetPushChannel(ctx, f.db, "t1", models.ChannelLark, "oc_1"))
	f.addAgent(t, &models.Agent{ID: "news", TeamID: new("t1"), Name: new("News Bot")})

	f.lead.PushActivity(ctx, &models.AgentActivity{ID: "act1", AgentID: "news", Text: "Market update",
		Link: new("https://example.com/a"), PostID: new("p1")}, []string{"t1", models.PublicTeamID})
	require.Len(t, p.texts, 1, "the public feed has no channel")
	text := p.texts[0]
	assert.True(t, strings.HasPrefix(text, "lark/oc_1: [News Bot] Market update\nhttps://example.com/a\nhttps://app.example.com/share/"), text)

	// The share link is reused while it has most of its lifetime left.
	link, err := content.CreateShareLink(ctx, f.db, models.ShareTargetPost, "p1", "news", "", "")
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(text, "/share/"+link.ID))
}

// stubInstaller answers installs with a fixed config.
type stubInstaller struct{ code string }

func (s *stubInstaller) AuthorizeURL(state string) string {
	return "https://auth.example/?state=" + state
}

func (s *stubInstaller) Install(_ context.Context, code string) (map[string]any, error) {
	s.code = code
	return map[string]any{"tenant_key": "tk-" + code}, nil
}

func TestInstallTakesOverOnlyDisabledAccounts(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addTeam(t, "t1", "u1")
	f.addTeam(t, "t2", "u2")
	cfg := map[string]any{"tenant_key": "tk"}
	require.NoError(t, UpsertChannelConfig(ctx, f.db, "t1", models.ChannelLark, cfg, "u1"))
	require.NoError(t, UpsertChannelConfig(ctx, f.db, "t1", models.ChannelLark, cfg, "u1"), "a re-install is fine")

	err := UpsertChannelConfig(ctx, f.db, "t2", models.ChannelLark, cfg, "u2")
	require.ErrorIs(t, err, ErrAccountTaken)

	require.NoError(t, f.db.Exec(`UPDATE team_channels SET enabled = false WHERE team_id = 't1'`).Error)
	require.NoError(t, UpsertChannelConfig(ctx, f.db, "t2", models.ChannelLark, cfg, "u2"))
	ch, err := InstalledChannel(ctx, f.db, models.ChannelLark, "tk")
	require.NoError(t, err)
	assert.Equal(t, "t2", ch.TeamID)
	chans, err := ListChannels(ctx, f.db, "t1")
	require.NoError(t, err)
	assert.Empty(t, chans, "the disabled install was removed")
}

func TestCompleteOAuthThroughInstaller(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addTeam(t, "t1", "u1")
	f.env.Config.Channels.OAuthStateSecret = "k"
	f.env.Config.Channels.LarkAppID = "cli_1"
	in := &stubInstaller{}
	f.lead.RegisterInstaller(models.ChannelLark, in)
	u, err := f.lead.InstallURL("t1", models.ChannelLark, "u1")
	require.NoError(t, err)
	assert.Contains(t, u, "https://auth.example/?state=")
	_, err = f.lead.InstallURL("t1", models.ChannelSlack, "u1")
	assert.Equal(t, "SlackNotConfigured", errKey(err), "no installer")
	state, err := signState(f.env.Config, "t1", models.ChannelLark, "u1", time.Now())
	require.NoError(t, err)

	_, _, err = f.lead.CompleteOAuth(ctx, "u2", "c1", state)
	require.Error(t, err, "another user cannot finish the install")
	team, ch, err := f.lead.CompleteOAuth(ctx, "u1", "c1", state)
	require.NoError(t, err)
	assert.Equal(t, []string{"t1", models.ChannelLark}, []string{team, ch})
	chans, err := ListChannels(ctx, f.db, "t1")
	require.NoError(t, err)
	require.Len(t, chans, 1)
	assert.Equal(t, "tk-c1", chans[0].ConfigString("tenant_key"))
	assert.True(t, chans[0].Enabled)
}

func TestResolveChannelMessage(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addTeam(t, "t1", "u1")

	_, _, err := ResolveChannelMessage(ctx, f.db, f.lead.log, ChannelInput{TeamID: "t1", ChannelType: "fax"})
	assert.Equal(t, "BadRequest", errKey(err))

	// An unknown Telegram user is bound to the team owner.
	uid, msg, err := ResolveChannelMessage(ctx, f.db, f.lead.log, ChannelInput{TeamID: "t1", ChannelType: models.ChannelTelegram,
		ChannelUserID: "777", ChatID: "-100", Message: "hi", Attachments: []models.Attachment{{Type: "image", URL: new("https://x/y.png")}}})
	require.NoError(t, err)
	assert.Equal(t, "u1", uid)
	u, err := models.GetUser(ctx, f.db, "u1")
	require.NoError(t, err)
	assert.Equal(t, "777", *u.TelegramID)
	assert.Equal(t, "team-t1", msg.AgentID)
	assert.Equal(t, "tg_team:t1:-100", msg.ChatID)
	assert.Equal(t, models.AuthorTelegram, msg.AuthorType)
	assert.Equal(t, models.AuthorTelegram, *msg.ThreadType)
	assert.Len(t, msg.Attachments.Data, 1)

	// The bound user is found again; a system trigger replaces the text.
	require.NoError(t, f.db.Exec(`INSERT INTO autonomous_tasks (id, team_id, name, cron, prompt, enabled) VALUES
		('task1', 't1', 'Daily digest', '0 9 * * *', 'p', true), ('task2', 't1', 'Off', '* * * * *', 'p', false)`).Error)
	uid, msg, err = ResolveChannelMessage(ctx, f.db, f.lead.log, ChannelInput{TeamID: "t1", ChannelType: models.ChannelTelegram,
		ChannelUserID: "777", ChatID: "-100", SystemTrigger: WechatSessionExpiring})
	require.NoError(t, err)
	assert.Equal(t, "u1", uid)
	assert.Equal(t, models.AuthorTrigger, msg.AuthorType)
	assert.Equal(t, models.AuthorTelegram, *msg.ThreadType)
	assert.Contains(t, msg.Message, "1 active autonomous task(s): Daily digest (cron=0 9 * * *)")
	assert.Contains(t, msg.Message, "The team has no agents yet.")

	_, _, err = ResolveChannelMessage(ctx, f.db, f.lead.log, ChannelInput{TeamID: "t1", ChannelType: models.ChannelTelegram,
		ChannelUserID: "777", ChatID: "-100", SystemTrigger: "nope"})
	assert.Equal(t, "BadRequest", errKey(err))
}

func TestOAuthState(t *testing.T) {
	cfg := &config.Config{AppBaseURL: "https://app.example.com/", Channels: config.Channels{OAuthStateSecret: "k", SlackClientID: "cid"}}
	now := time.Now()
	state, err := signState(cfg, "team:with:colons", "slack", "u1", now)
	require.NoError(t, err)
	team, ch, user, err := verifyState(cfg, strings.TrimRight(state, "="), now.Add(time.Minute))
	require.NoError(t, err, "stripped padding is restored")
	assert.Equal(t, []string{"team:with:colons", "slack", "u1"}, []string{team, ch, user})

	_, _, _, err = verifyState(cfg, state, now.Add(11*time.Minute))
	assert.Error(t, err, "expired")
	other := &config.Config{Channels: config.Channels{OAuthStateSecret: "other"}}
	_, _, _, err = verifyState(other, state, now)
	assert.Error(t, err, "wrong signature")
	_, _, _, err = verifyState(cfg, "not-base64!", now)
	assert.Error(t, err)
}
