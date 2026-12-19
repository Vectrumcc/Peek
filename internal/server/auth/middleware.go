package auth

import (
	"context"
	"net/http"
	"strings"

	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/devices"
	"github.com/johannSo/ai-head/internal/server/httpx"
)

type ctxKey struct{}

// UserFrom returns the authenticated user set by RequireSession.
func UserFrom(ctx context.Context) *User {
	u, _ := ctx.Value(ctxKey{}).(*User)
	return u
}

// RequireSession rejects requests without a valid aihead_session cookie (401).
func RequireSession(d *deps.Deps) func(http.Handler) http.Handler {
	svc := serviceFor(d)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie(CookieName)
			if err != nil {
				httpx.Error(w, 401, "authentication required")
				return
			}
			u, err := svc.UserFromSession(r.Context(), c.Value)
			if err != nil {
				httpx.Error(w, 401, "authentication required")
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
		})
	}
}

// CSRF requires X-Requested-With: aihead on non-GET/HEAD/OPTIONS requests.
func CSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if r.Header.Get("X-Requested-With") != "aihead" {
				httpx.Error(w, 403, "missing X-Requested-With header")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// RequireDevice authenticates `Authorization: Bearer aih_dev_...` and puts the
// *devices.Device in the context (devices.FromContext). It lives here but the
// Device type and token lookup live in package devices (which must not import
// auth).
func RequireDevice(d *deps.Deps) func(http.Handler) http.Handler {
	svc := devices.NewServiceFor(d)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || !strings.HasPrefix(tok, "aih_dev_") {
				httpx.Error(w, 401, "device token required")
				return
			}
			dev, err := svc.Authenticate(r.Context(), tok)
			if err != nil {
				httpx.Error(w, 401, "invalid device token")
				return
			}
			next.ServeHTTP(w, r.WithContext(devices.WithDevice(r.Context(), dev)))
		})
	}
}
