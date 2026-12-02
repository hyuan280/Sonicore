package rest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/external/netease"
)

// NewNeteaseCookieTestHandler builds the admin endpoint for checking a candidate cookie.
func NewNeteaseCookieTestHandler(probe func(context.Context, string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var req struct {
			Cookie string `json:"cookie"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&req); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
			writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
			return
		}
		cookie, err := netease.NormalizeLoginCookie(req.Cookie)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"status": "invalid_cookie"})
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		err = probe(ctx, cookie)
		status, result := http.StatusOK, "ok"
		if err != nil {
			status, result = http.StatusBadGateway, "upstream_error"
			var upstream *netease.UpstreamError
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				status, result = http.StatusGatewayTimeout, "timeout"
			case errors.As(err, &upstream):
				switch {
				case upstream.BusinessCode == 50000005 || upstream.HTTPStatus == http.StatusUnauthorized:
					status, result = http.StatusUnprocessableEntity, "not_logged_in"
				case upstream.BusinessCode == 405 || upstream.BusinessCode == 429 || upstream.HTTPStatus == http.StatusTooManyRequests:
					status, result = http.StatusTooManyRequests, "rate_limited"
				}
			}
		}
		writeJSON(w, status, map[string]string{"status": result})
	}
}
