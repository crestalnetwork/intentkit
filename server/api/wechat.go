package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// WeChat bot login: the UI shows an iLink QR code, polls its status until
// the user confirms the scan, then saves the returned bot credentials as
// the team's WeChat channel.

// ilinkBaseURL is the iLink bot API; a variable for tests.
var ilinkBaseURL = "https://ilinkai.weixin.qq.com"

// ilinkTimeout bounds an iLink call; the status endpoint long-polls.
const ilinkTimeout = 30 * time.Second

type wechatQRCode struct {
	QRCode           string `json:"qrcode"`
	QRCodeImgContent string `json:"qrcode_img_content"`
}

// wechatCredentials are the bot credentials of a confirmed scan.
type wechatCredentials struct {
	BotToken   *string `json:"bot_token"`
	BaseURL    *string `json:"baseurl"`
	ILinkBotID *string `json:"ilink_bot_id"`
	UserID     *string `json:"user_id"`
}

type wechatQRStatus struct {
	Status string `json:"status"`
	wechatCredentials
}

func errILink(msg string) error { return errHTTP(http.StatusBadGateway, "WechatApiError", msg) }

// ilinkGet calls an iLink endpoint and decodes its JSON reply into out.
func (s *Server) ilinkGet(ctx context.Context, path string, q url.Values, out any) error {
	err := tool.DoJSONWith(ctx, s.env.HTTP, tool.Request{URL: ilinkBaseURL + path, Query: q, Timeout: ilinkTimeout, MaxBytes: 1 << 20}, out)
	var he *tool.HTTPError
	if errors.As(err, &he) {
		return errILink(fmt.Sprintf("iLink API returned %d", he.Status))
	}
	return err
}

func (s *Server) wechatQRCode(c *echo.Context) error {
	var out wechatQRCode
	if err := s.ilinkGet(c.Request().Context(), "/ilink/bot/get_bot_qrcode", url.Values{"bot_type": {"3"}}, &out); err != nil {
		return err
	}
	if out.QRCode == "" {
		return errILink("iLink API did not return qrcode")
	}
	return c.JSON(http.StatusOK, out)
}

func (s *Server) wechatQRStatus(c *echo.Context) error {
	code := c.QueryParam("qrcode")
	if code == "" {
		return validation("Field 'query -> qrcode' is required")
	}
	var out wechatQRStatus
	err := s.ilinkGet(c.Request().Context(), "/ilink/bot/get_qrcode_status", url.Values{"qrcode": {code}}, &out)
	if errors.Is(err, context.DeadlineExceeded) {
		// The long poll ended without a scan.
		return c.JSON(http.StatusOK, wechatQRStatus{Status: "pending"})
	}
	if err != nil {
		return err
	}
	if out.Status == "" {
		out.Status = "pending"
	}
	return c.JSON(http.StatusOK, out)
}

// wechatConnect saves the bot credentials of a confirmed scan as the
// team's WeChat channel.
func (s *Server) wechatConnect(c *echo.Context, teamID, userID string) error {
	var req wechatCredentials
	if err := bind(c, &req); err != nil {
		return err
	}
	if req.BotToken == nil || req.BaseURL == nil || req.ILinkBotID == nil || req.UserID == nil {
		return validation("Fields 'bot_token', 'baseurl', 'ilink_bot_id' and 'user_id' are required")
	}
	ch, err := lead.SetChannel(c.Request().Context(), s.env.DB, teamID, models.ChannelWechat, map[string]any{
		"bot_token": *req.BotToken, "baseurl": *req.BaseURL, "ilink_bot_id": *req.ILinkBotID, "user_id": *req.UserID,
	}, userID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, ch)
}
