package rest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sonicore/server/internal/infrastructure/external/netease"
)

func TestNeteaseCookieTestHandler(t *testing.T) {
	const candidate = "MUSIC_U=test-session; __csrf=test-csrf"
	for _, tc := range []struct {
		name string
		body string
		err  error
		code int
		want string
	}{
		{name: "success", code: http.StatusOK, want: "ok"},
		{name: "multiline", body: `{"cookie":"MUSIC_U=test-session;\n  __csrf=test-csrf"}`, code: http.StatusOK, want: "ok"},
		{name: "expired", err: &netease.UpstreamError{HTTPStatus: 200, BusinessCode: 50000005}, code: http.StatusUnprocessableEntity, want: "not_logged_in"},
		{name: "business limit", err: &netease.UpstreamError{HTTPStatus: 200, BusinessCode: 405}, code: http.StatusTooManyRequests, want: "rate_limited"},
		{name: "HTTP limit", err: &netease.UpstreamError{HTTPStatus: 429}, code: http.StatusTooManyRequests, want: "rate_limited"},
		{name: "timeout", err: context.DeadlineExceeded, code: http.StatusGatewayTimeout, want: "timeout"},
		{name: "upstream failure", err: errors.New(candidate), code: http.StatusBadGateway, want: "upstream_error"},
		{name: "missing login", body: `{"cookie":"MUSIC_A=anonymous"}`, code: http.StatusBadRequest, want: "invalid_cookie"},
		{name: "invalid header value", body: `{"cookie":"MUSIC_U=test-session; other=\u0000"}`, code: http.StatusBadRequest, want: "invalid_cookie"},
		{name: "duplicate login", body: `{"cookie":"MUSIC_U=test-session; MUSIC_U="}`, code: http.StatusBadRequest, want: "invalid_cookie"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body
			if body == "" {
				body = `{"cookie":"` + candidate + `"}`
			}
			called := 0
			handler := NewNeteaseCookieTestHandler(func(ctx context.Context, cookie string) error {
				called++
				assert.Equal(t, candidate, cookie)
				_, hasDeadline := ctx.Deadline()
				assert.True(t, hasDeadline)
				return tc.err
			})
			w := httptest.NewRecorder()
			handler(w, httptest.NewRequest(http.MethodPost, "/api/admin/settings/source/netease/test", strings.NewReader(body)))
			assert.Equal(t, tc.code, w.Code)
			assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			assert.JSONEq(t, `{"status":"`+tc.want+`"}`, w.Body.String())
			if tc.code == http.StatusBadRequest {
				assert.Zero(t, called)
			} else {
				assert.Equal(t, 1, called)
			}
		})
	}
}

func TestNeteaseCookieTestHandlerRejectsOversizedBody(t *testing.T) {
	handler := NewNeteaseCookieTestHandler(func(context.Context, string) error {
		t.Fatal("oversized request must not reach the probe")
		return nil
	})
	body := `{"cookie":"MUSIC_U=` + strings.Repeat("x", 16<<10) + `"}`
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/api/admin/settings/source/netease/test", strings.NewReader(body)))
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), `"code":4`)
}
