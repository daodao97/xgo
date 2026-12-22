package xadmin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTurnstileRegistration(t *testing.T) {
	resetEmailCodeTest(t)
	t.Cleanup(func() { SetLoginTurnstile(nil) })
	conf := &LoginTurnstileConf{SiteKey: "public", SecretKey: "private"}
	SetLoginTurnstile(conf)
	conf.SiteKey = "changed"

	status := func() string {
		w := httptest.NewRecorder()
		emailCodeStatusHandler(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return w.Body.String()
	}
	assert.JSONEq(t, `{"code":0,"data":{"enabled":false,"turnstile_site_key":"public"}}`, status())
	assert.Equal(t, 4008, postJSON(loginHandler, `{"username":"test"}`).Code)

	SetLoginTurnstile(nil)
	assert.JSONEq(t, `{"code":0,"data":{"enabled":false}}`, status())
	assert.True(t, checkTurnstile(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), "", "login"))
}

func TestTurnstileGuardsBothHandlers(t *testing.T) {
	resetEmailCodeTest(t)
	setEmailCodeTestEnv(t, "dev")
	t.Cleanup(func() { SetLoginTurnstile(nil) })

	sent := 0
	SetLoginEmailCodeSender(func(context.Context, string, string) error {
		sent++
		return nil
	})
	var calls []string
	SetLoginTurnstile(&LoginTurnstileConf{
		SiteKey: "public",
		Verifier: func(ctx context.Context, token, action string) error {
			_, ok := ctx.Deadline()
			assert.True(t, ok)
			calls = append(calls, action)
			if action == "email_code" && token == "valid" {
				return nil
			}
			return errors.New("内部错误")
		},
	})

	for _, handler := range []http.HandlerFunc{loginHandler, emailCodeHandler} {
		for _, token := range []string{"", "  ", strings.Repeat("x", 2049), "invalid"} {
			resp := postJSON(handler, `{"username":"test","turnstile_token":"`+token+`"}`)
			require.Equal(t, 4008, resp.Code)
			assert.NotContains(t, resp.Message, "内部错误")
		}
	}
	assert.Equal(t, []string{"login", "email_code"}, calls)
	require.Zero(t, sent)
	resp := postJSON(emailCodeHandler, `{"email":"user@example.com","turnstile_token":"valid"}`)
	assert.Zero(t, resp.Code)
	assert.Equal(t, 1, sent)
}

type turnstileTransport func(*http.Request) (*http.Response, error)

func (f turnstileTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestTurnstileSiteverify(t *testing.T) {
	old := turnstileClient
	t.Cleanup(func() { turnstileClient = old })
	SetLoginTurnstile(&LoginTurnstileConf{SiteKey: "public", SecretKey: "private", Hostname: "admin.example.com"})
	t.Cleanup(func() { SetLoginTurnstile(nil) })
	for _, tc := range []struct {
		name   string
		status int
		body   string
		valid  bool
	}{
		{"通过", 200, `{"success":true,"action":"login","hostname":"admin.example.com"}`, true},
		{"验证失败", 200, `{"success":false,"action":"login","hostname":"admin.example.com"}`, false},
		{"用途不符", 200, `{"success":true,"action":"email_code","hostname":"admin.example.com"}`, false},
		{"域名不符", 200, `{"success":true,"action":"login","hostname":"other.example.com"}`, false},
		{"响应无效", 200, `<html>`, false},
		{"服务异常", 503, `{"success":true,"action":"login","hostname":"admin.example.com"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turnstileClient = &http.Client{Transport: turnstileTransport(func(req *http.Request) (*http.Response, error) {
				assert.Equal(t, http.MethodPost, req.Method)
				assert.Equal(t, "https://challenges.cloudflare.com/turnstile/v0/siteverify", req.URL.String())
				assert.Equal(t, "private", req.PostFormValue("secret"))
				assert.Equal(t, "test+token", req.PostFormValue("response"))
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			require.Equal(t, tc.valid, checkTurnstile(w, req, "test+token", "login"))
		})
	}
}
