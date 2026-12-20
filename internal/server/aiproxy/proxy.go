package aiproxy

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/deps"
)

// MountProxy registers the /v1 and /v1beta endpoints. They authenticate with
// an aih_key_ (Authorization: Bearer, x-api-key or x-goog-api-key), are
// reverse-proxied unchanged to the CLIProxyAPI sidecar, and must be mounted
// outside the session/CSRF groups.
func MountProxy(r chi.Router, d *deps.Deps) {
	p := &api{d: d}
	r.HandleFunc("/v1/*", p.proxy)
	r.HandleFunc("/v1beta/*", p.proxy)
}

// sidecar has no overall timeout (streams can be long); only dialing and
// time-to-first-byte are bounded. Compression is left to the client: the
// Accept-Encoding header and the sidecar's Content-Encoding pass through.
var sidecar = &http.Transport{
	Proxy:                 nil, // the sidecar is on the internal network
	DialContext:           (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	ResponseHeaderTimeout: 10 * time.Minute,
	IdleConnTimeout:       90 * time.Second,
	MaxIdleConnsPerHost:   16,
	DisableCompression:    true,
}

// writeErr answers in the endpoint's own error shape: Anthropic for
// /v1/messages*, OpenAI for everything else.
func writeErr(w http.ResponseWriter, r *http.Request, status int, errType, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if strings.HasPrefix(r.URL.Path, "/v1/messages") {
		if errType == "invalid_request_error" && status == http.StatusUnauthorized {
			errType = "authentication_error"
		}
		if errType == "server_error" {
			errType = "api_error"
		}
		json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": errType, "message": msg}})
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": msg, "type": errType}})
}

// clientKey extracts the proxy key from the three headers CLIProxyAPI accepts.
func clientKey(r *http.Request) string {
	if b, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && strings.TrimSpace(b) != "" {
		return strings.TrimSpace(b)
	}
	if k := r.Header.Get("x-api-key"); k != "" {
		return k
	}
	return r.Header.Get("x-goog-api-key")
}

// authenticate resolves the request's key and bumps last_used_at at most once a minute.
func (a *api) authenticate(r *http.Request) error {
	key := clientKey(r)
	if !strings.HasPrefix(key, "aih_key_") {
		return ErrBadKey
	}
	keyID, _, err := LookupKey(r.Context(), a.d, key)
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	a.d.DB.SQL.ExecContext(context.WithoutCancel(r.Context()),
		`UPDATE ai_keys SET last_used_at=? WHERE id=? AND (last_used_at IS NULL OR last_used_at<?)`,
		now, keyID, now-60_000)
	return nil
}

// allowedExact are the sidecar's client routes the hub exposes (reference
// §2.7). /v1/tunnel and everything else the sidecar might serve stay private.
var allowedExact = map[string]bool{
	"/v1/models":                true,
	"/v1/chat/completions":      true,
	"/v1/completions":           true,
	"/v1/messages":              true,
	"/v1/messages/count_tokens": true,
	"/v1/responses":             true, // POST and the WebSocket GET
	"/v1/responses/compact":     true,
	"/v1beta/models":            true,
}

// allowedPrefix are route families with a variable tail.
var allowedPrefix = []string{"/v1/images/", "/v1beta/models/"}

// routeAllowed reports whether the request path is a vetted client route. Paths
// that are not in canonical form (dot segments, doubled slashes, encoded
// dots/slashes/backslashes, trailing slash) are never allowed.
func routeAllowed(u *url.URL) bool {
	raw := u.EscapedPath()
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "%2e") || strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(raw, "\\") {
		return false
	}
	if path.Clean(u.Path) != u.Path {
		return false
	}
	if allowedExact[u.Path] {
		return true
	}
	for _, p := range allowedPrefix {
		if strings.HasPrefix(u.Path, p) && len(u.Path) > len(p) {
			return true
		}
	}
	return false
}

func (a *api) proxy(w http.ResponseWriter, r *http.Request) {
	if !routeAllowed(r.URL) {
		writeErr(w, r, http.StatusNotFound, "invalid_request_error", "not found")
		return
	}
	if err := a.authenticate(r); err != nil {
		if errors.Is(err, ErrBadKey) {
			writeErr(w, r, http.StatusUnauthorized, "invalid_request_error", "invalid api key")
		} else {
			writeErr(w, r, http.StatusInternalServerError, "server_error", "internal error")
		}
		return
	}
	if a.d.AI == nil {
		writeErr(w, r, http.StatusServiceUnavailable, "server_error", "AI proxy not configured")
		return
	}
	target, err := url.Parse(a.d.AI.BaseURL())
	if err != nil || target.Host == "" {
		writeErr(w, r, http.StatusServiceUnavailable, "server_error", "AI proxy not configured")
		return
	}
	// HTTP/1 servers stop reading the request body once the response starts.
	// The reverse proxy's transport is still sending it when the sidecar
	// answers early (or streams from the first byte), and the resulting
	// read error would kill the upstream connection and truncate the stream.
	http.NewResponseController(w).EnableFullDuplex()
	(&httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = target.Host
			pr.SetXForwarded()
		},
		FlushInterval: -1,
		Transport:     sidecar,
		ModifyResponse: func(resp *http.Response) error {
			for k := range resp.Header { // the hub owns CORS, not the sidecar
				if strings.HasPrefix(k, "Access-Control-") {
					resp.Header.Del(k)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil { // client went away
				return
			}
			var oe *net.OpError
			if errors.As(err, &oe) && oe.Op == "dial" {
				writeErr(w, r, http.StatusServiceUnavailable, "server_error", "AI proxy unavailable")
				return
			}
			writeErr(w, r, http.StatusBadGateway, "server_error", "AI proxy upstream error")
		},
	}).ServeHTTP(w, r)
}
