package wechat

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// iLink is WeChat's bot API: a proprietary long-poll HTTP API on the
// account's base URL (returned by the QR login), plus an encrypted CDN for
// media.

// channelVersion is the client version iLink expects in base_info.
const channelVersion = "1.0.2"

// Message and item types.
const (
	messageTypeBot     = 2
	messageStateFinish = 2

	itemText  = 1
	itemImage = 2
	itemVoice = 3
	itemFile  = 4
	itemVideo = 5
)

// Upload media types (getuploadurl numbers them differently from items).
const (
	uploadImage = 1
	uploadVideo = 2
	uploadFile  = 4
)

// retWindowClosed: the user has not written within the reply window, so
// the bot may not message them.
const retWindowClosed = -2

// ilinkError is a call iLink answered with a non-zero ret.
type ilinkError struct {
	Path string
	Ret  int
	Msg  string
}

func (e *ilinkError) Error() string {
	return fmt.Sprintf("iLink %s: ret=%d %s", e.Path, e.Ret, e.Msg)
}

// account is a team's bot credentials (team_channels.config).
type account struct {
	token, base, botID string
}

func accountOf(ch *models.TeamChannel) account {
	return account{token: ch.ConfigString("bot_token"), base: strings.TrimRight(ch.ConfigString("baseurl"), "/"),
		botID: ch.ConfigString("ilink_bot_id")}
}

// client calls iLink for one account. The base URL is the team's config,
// so calls go through the SSRF-guarded client.
type client struct {
	account
	http *http.Client
}

type baseInfo struct {
	ChannelVersion string `json:"channel_version,omitempty"`
}

type cdnMedia struct {
	URL               string `json:"url,omitempty"`
	EncryptQueryParam string `json:"encrypt_query_param"`
	AESKey            string `json:"aes_key"`
	EncryptType       int    `json:"encrypt_type"`
}

// Inbound items carry their AES key as hex in the top-level aeskey (which
// wins over media.aes_key); some carry the CDN URL on the item.
type mediaItem struct {
	Media     cdnMedia `json:"media"`
	AESKeyHex string   `json:"aeskey,omitempty"`
	URL       string   `json:"url,omitempty"`
}

type item struct {
	Type      int        `json:"type"`
	TextItem  *textItem  `json:"text_item,omitempty"`
	ImageItem *imageItem `json:"image_item,omitempty"`
	VoiceItem *voiceItem `json:"voice_item,omitempty"`
	VideoItem *videoItem `json:"video_item,omitempty"`
	FileItem  *fileItem  `json:"file_item,omitempty"`
}

type textItem struct {
	Text string `json:"text"`
}

type imageItem struct {
	mediaItem
	MidSize int `json:"mid_size"`
}

type voiceItem struct {
	mediaItem
	Duration int `json:"duration,omitempty"`
}

type videoItem struct {
	mediaItem
	Duration int `json:"duration,omitempty"`
}

type fileItem struct {
	mediaItem
	FileName string `json:"file_name"`
	FileSize int    `json:"file_size"`
}

// message is an inbound message.
type message struct {
	// MessageID identifies the message when iLink sends one (dedup).
	MessageID    int64  `json:"message_id"`
	FromUserID   string `json:"from_user_id"`
	MessageType  int    `json:"message_type"`
	ContextToken string `json:"context_token"`
	ItemList     []item `json:"item_list"`
}

// uin is a random X-WECHAT-UIN header value: base64 of a decimal uint32.
func uin() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return base64.StdEncoding.EncodeToString([]byte(strconv.FormatUint(uint64(binary.BigEndian.Uint32(b[:])), 10)))
}

// status is the result code every iLink reply carries (set on failure).
type status struct {
	Ret    int    `json:"ret"`
	ErrMsg string `json:"errmsg"`
}

func (s *status) result() *status { return s }

// reply is a decoded iLink reply.
type reply interface{ result() *status }

// call posts body to path and decodes the reply into out (nil when only
// the status matters); a non-zero ret is an *ilinkError.
func (c *client) call(ctx context.Context, path string, body any, out reply, timeout time.Duration) error {
	if out == nil {
		out = &status{}
	}
	data, err := tool.Do(ctx, c.http, tool.Request{Method: http.MethodPost, URL: c.base + path, Body: body,
		Timeout: timeout, MaxBytes: 8 << 20, Headers: map[string]string{
			"AuthorizationType": "ilink_bot_token",
			"Authorization":     "Bearer " + c.token,
			"X-WECHAT-UIN":      uin(),
		}})
	if err != nil {
		return fmt.Errorf("iLink %s: %w", path, err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("iLink %s: decode reply: %w", path, err)
	}
	if st := out.result(); st.Ret != 0 {
		return &ilinkError{Path: path, Ret: st.Ret, Msg: st.ErrMsg}
	}
	return nil
}

// pollSeconds is how long iLink holds a getupdates without messages.
const pollSeconds = 30

// getUpdates long-polls for messages after the cursor buf, returning them
// with the next cursor.
func (c *client) getUpdates(ctx context.Context, buf string) ([]message, string, error) {
	var out struct {
		status
		Msgs          []message `json:"msgs"`
		GetUpdatesBuf string    `json:"get_updates_buf"`
	}
	err := c.call(ctx, "/ilink/bot/getupdates", map[string]any{
		"get_updates_buf": buf, "longpolling_timeout": pollSeconds, "base_info": baseInfo{ChannelVersion: channelVersion},
	}, &out, (pollSeconds+15)*time.Second)
	return out.Msgs, out.GetUpdatesBuf, err
}

// send sends one item to a user, in reply to the message whose context
// token it echoes.
func (c *client) send(ctx context.Context, to, contextToken string, it item) error {
	// Text names the bot as sender, media leaves it empty (as the
	// integration this replaces did).
	from := ""
	if it.Type == itemText {
		from = c.botID
	}
	return c.call(ctx, "/ilink/bot/sendmessage", map[string]any{
		"msg": map[string]any{
			"from_user_id": from, "to_user_id": to, "client_id": models.NewID(),
			"message_type": messageTypeBot, "message_state": messageStateFinish,
			"context_token": contextToken, "item_list": []item{it},
		},
		"base_info": baseInfo{},
	}, nil, 30*time.Second)
}

func (c *client) sendText(ctx context.Context, to, contextToken, text string) error {
	return c.send(ctx, to, contextToken, item{Type: itemText, TextItem: &textItem{Text: text}})
}

func (c *client) sendTyping(ctx context.Context, user, ticket string) error {
	return c.call(ctx, "/ilink/bot/sendtyping", map[string]any{
		"ilink_user_id": user, "typing_ticket": ticket, "status": 1, "base_info": baseInfo{},
	}, nil, 10*time.Second)
}

// typingTicket fetches the ticket sendtyping needs for a user.
func (c *client) typingTicket(ctx context.Context, user, contextToken string) (string, error) {
	var out struct {
		status
		TypingTicket string `json:"typing_ticket"`
	}
	err := c.call(ctx, "/ilink/bot/getconfig", map[string]any{
		"ilink_user_id": user, "context_token": contextToken, "base_info": baseInfo{},
	}, &out, 10*time.Second)
	return out.TypingTicket, err
}

// uploadURL asks for an upload slot for an encrypted file.
func (c *client) uploadURL(ctx context.Context, params map[string]any) (string, error) {
	var out struct {
		status
		UploadParam string `json:"upload_param"`
	}
	params["base_info"] = baseInfo{ChannelVersion: channelVersion}
	if err := c.call(ctx, "/ilink/bot/getuploadurl", params, &out, 30*time.Second); err != nil {
		return "", err
	}
	if out.UploadParam == "" {
		return "", fmt.Errorf("iLink getuploadurl: empty upload_param")
	}
	return out.UploadParam, nil
}
