package lead

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hack-fan/x/xerr"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/models"
)

// OAuth installs of the centralized Slack/Lark apps. Each team installs
// the one official app into its own workspace; the provider redirects to
// the SPA, which relays code + state to CompleteOAuth with the admin's
// session.
//
// SECURITY: the signed state carries team, channel and the initiating
// user, so a phished install link cannot bind a victim's workspace to the
// attacker's team: only the admin who started the install can finish it.

const stateMaxAge = 600 * time.Second

var errInvalidState = errors.New("invalid OAuth state")

func stateSecret(cfg *config.Config) (string, error) {
	if s := cfg.Channels.OAuthStateSecret; s != "" {
		return s, nil
	}
	return "", errors.New("OAUTH_STATE_SECRET is not configured")
}

func stateSig(secret, payload string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(payload))
	return hex.EncodeToString(m.Sum(nil))
}

// signState HMAC-signs team:channel:user:timestamp into an opaque token.
func signState(cfg *config.Config, teamID, channelType, userID string, now time.Time) (string, error) {
	secret, err := stateSecret(cfg)
	if err != nil {
		return "", err
	}
	payload := fmt.Sprintf("%s:%s:%s:%d", teamID, channelType, userID, now.Unix())
	return base64.URLEncoding.EncodeToString([]byte(payload + ":" + stateSig(secret, payload))), nil
}

// verifyState returns the team, channel and user of a valid, fresh state.
func verifyState(cfg *config.Config, state string, now time.Time) (teamID, channelType, userID string, err error) {
	secret, err := stateSecret(cfg)
	if err != nil {
		return "", "", "", err
	}
	// Proxies may strip the base64 padding of the redirected parameter.
	if r := len(state) % 4; r != 0 {
		state += strings.Repeat("=", 4-r)
	}
	raw, decErr := base64.URLEncoding.DecodeString(state)
	if decErr != nil {
		return "", "", "", errInvalidState
	}
	// The team id is leftmost so it may contain colons; the other parts
	// cannot.
	parts := make([]string, 0, 5)
	s := string(raw)
	for range 4 {
		i := strings.LastIndexByte(s, ':')
		if i < 0 {
			return "", "", "", errInvalidState
		}
		parts = append(parts, s[i+1:])
		s = s[:i]
	}
	sig, ts, userID, channelType, teamID := parts[0], parts[1], parts[2], parts[3], s
	payload := teamID + ":" + channelType + ":" + userID + ":" + ts
	if !hmac.Equal([]byte(stateSig(secret, payload)), []byte(sig)) {
		return "", "", "", errInvalidState
	}
	issued, convErr := strconv.ParseInt(ts, 10, 64)
	if convErr != nil || now.Unix()-issued > int64(stateMaxAge.Seconds()) {
		return "", "", "", errInvalidState
	}
	return teamID, channelType, userID, nil
}

// Installer is a channel service's side of an OAuth install of its app.
type Installer interface {
	// AuthorizeURL is the platform's consent page carrying state, "" when
	// the app is not configured.
	AuthorizeURL(state string) string
	// Install exchanges the code, returning the channel config to store.
	Install(ctx context.Context, code string) (map[string]any, error)
}

// InstallURL returns the consent page a team admin follows to install the
// channel's app into their workspace or tenant.
func (l *Lead) InstallURL(teamID, channelType, userID string) (string, error) {
	if channelType == "" {
		return "", xerr.New(http.StatusBadRequest, "BadRequest", "channel type is required")
	}
	name := strings.ToUpper(channelType[:1]) + channelType[1:]
	notConfigured := func(msg string) error { return xerr.New(http.StatusBadRequest, name+"NotConfigured", msg) }
	state, err := signState(l.env.Config, teamID, channelType, userID, time.Now())
	if err != nil {
		return "", notConfigured(err.Error())
	}
	var u string
	if in := l.installers[channelType]; in != nil {
		u = in.AuthorizeURL(state)
	}
	if u == "" {
		return "", notConfigured(name + " OAuth is not configured")
	}
	return u, nil
}

// RegisterInstaller routes installs of a channel type to in. Register
// before serving.
func (l *Lead) RegisterInstaller(channelType string, in Installer) {
	l.installers[channelType] = in
}

// CompleteOAuth finishes a Slack/Lark install for the signed-in admin and
// returns the bound team and channel. The state must be valid and fresh,
// issued to this user, who must be an admin of its team.
func (l *Lead) CompleteOAuth(ctx context.Context, userID, code, state string) (teamID, channelType string, err error) {
	env := l.env
	failed := xerr.New(http.StatusBadRequest, "OAuthFailed", "Could not complete the connection. Please try again.")
	invalid := func(msg string) error { return xerr.New(http.StatusBadRequest, "InvalidOAuthState", msg) }
	teamID, channelType, stateUser, err := verifyState(env.Config, state, time.Now())
	if errors.Is(err, errInvalidState) {
		return "", "", invalid("OAuth state is invalid or expired")
	}
	if err != nil {
		env.Log.Error("oauth completion failed", zap.Error(err))
		return "", "", failed
	}
	if stateUser != userID {
		return "", "", invalid("OAuth state was issued for a different user")
	}
	role, err := models.MemberRole(ctx, env.DB, teamID, userID)
	if err != nil {
		return "", "", err
	}
	if models.RoleLevel(role) < models.RoleLevel(models.RoleAdmin) {
		return "", "", xerr.New(http.StatusForbidden, "NotTeamAdmin", "Admin or owner role required")
	}
	in := l.installers[channelType]
	if in == nil {
		return "", "", invalid("Unknown OAuth channel: " + channelType)
	}
	err = l.install(ctx, in, teamID, channelType, userID, code)
	if errors.Is(err, ErrAccountTaken) {
		return "", "", err
	}
	if err != nil {
		env.Log.Error("oauth completion failed", zap.String("team", teamID), zap.String("channel", channelType), zap.Error(err))
		return "", "", failed
	}
	return teamID, channelType, nil
}

// install runs the exchange of the channel's service and stores the
// install as the team's channel.
func (l *Lead) install(ctx context.Context, in Installer, teamID, channelType, userID, code string) error {
	cfg, err := in.Install(ctx, code)
	if err != nil {
		return err
	}
	// The code is spent: store the install even if the client left.
	return UpsertChannelConfig(context.WithoutCancel(ctx), l.env.DB, teamID, channelType, cfg, userID)
}
