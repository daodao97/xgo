package xadmin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/daodao97/xgo/xhttp"
)

const (
	turnstileLogin     = "login"
	turnstileEmailCode = "email_code"
	turnstileURL       = "https://challenges.cloudflare.com/turnstile/v0/siteverify"
)

// TurnstileVerifier 校验一次性令牌及其用途，成功时返回 nil。
// action 为 login（登录）或 email_code（发送邮件验证码）。
type TurnstileVerifier func(ctx context.Context, token, action string) error

// LoginTurnstileConf 默认使用 SiteKey 和 SecretKey 接入 Cloudflare。
// 自定义管理页需在两个请求的 JSON 中分别提交对应的 turnstile_token。
type LoginTurnstileConf struct {
	SiteKey   string
	SecretKey string            `json:"-"`
	Hostname  string            // 可选，限制签发令牌的前端域名。
	Verifier  TurnstileVerifier `json:"-"` // 可选，替代内置的 Cloudflare 校验。
}

var loginTurnstile atomic.Pointer[LoginTurnstileConf]

// 禁止跟随重定向，避免将密钥转发给其他地址。
var turnstileClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// SetLoginTurnstile 在所有环境启用登录和邮件发码的人机验证，传 nil 关闭。
func SetLoginTurnstile(conf *LoginTurnstileConf) {
	if conf == nil {
		loginTurnstile.Store(nil)
		return
	}

	c := *conf
	c.SiteKey = strings.TrimSpace(c.SiteKey)
	c.SecretKey = strings.TrimSpace(c.SecretKey)
	c.Hostname = strings.TrimSpace(c.Hostname)
	if c.Verifier == nil {
		c.Verifier = c.verify
	}
	loginTurnstile.Store(&c)
}

func checkTurnstile(w http.ResponseWriter, r *http.Request, token, action string) bool {
	conf := loginTurnstile.Load()
	if conf == nil {
		return true
	}

	token = strings.TrimSpace(token)
	if conf.SiteKey != "" && token != "" && len(token) <= 2048 {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if conf.Verifier(ctx, token, action) == nil {
			return true
		}
	}
	xhttp.ResponseJson(w, Map{"code": 4008, "message": "人机验证失败，请重试"})
	return false
}

func (c LoginTurnstileConf) verify(ctx context.Context, token, action string) error {
	if c.SecretKey == "" {
		return errors.New("缺少 Turnstile 密钥")
	}
	form := url.Values{"secret": {c.SecretKey}, "response": {token}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, turnstileURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := turnstileClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("Turnstile 服务异常")
	}

	var result struct {
		Success  bool   `json:"success"`
		Action   string `json:"action"`
		Hostname string `json:"hostname"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result); err != nil {
		return err
	}
	if !result.Success || result.Action != action || (c.Hostname != "" && !strings.EqualFold(result.Hostname, c.Hostname)) {
		return errors.New("Turnstile 校验未通过")
	}
	return nil
}
