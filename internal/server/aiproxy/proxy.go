package aiproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/httpx"
)

const maxRequestBody = 64 << 20

// MountProxy registers the /v1 endpoints. They authenticate with an aih_key_
// (Authorization: Bearer or x-api-key) and must be mounted outside the
// session/CSRF groups.
func MountProxy(r chi.Router, d *deps.Deps) {
	p := &api{d: d}
	r.Get("/v1/models", p.models)
	r.Post("/v1/chat/completions", p.forward(ProtoChat, "/chat/completions", true))
	r.Post("/v1/responses", p.forward(ProtoResponses, "/responses", true))
	r.Post("/v1/messages", p.forward(ProtoAnthropic, "/messages", true))
	r.Post("/v1/messages/count_tokens", p.forward(ProtoAnthropic, "/messages/count_tokens", false))
}

// upstream has no overall timeout (streams can be long); only dial, TLS and
// time-to-first-byte are bounded. Compression is never negotiated so usage can
// be parsed from plain bytes.
var upstream = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout:   15 * time.Second,
	ResponseHeaderTimeout: 5 * time.Minute,
	IdleConnTimeout:       90 * time.Second,
	MaxIdleConnsPerHost:   16,
	DisableCompression:    true,
	ForceAttemptHTTP2:     true,
}, CheckRedirect: httpx.SameHostRedirect}

// ---- errors in the endpoint's own shape ----

func writeErr(w http.ResponseWriter, protocol string, status int, errType, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if protocol == ProtoAnthropic {
		json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": errType, "message": msg}})
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": msg, "type": errType}})
}

func (a *api) unauthorized(w http.ResponseWriter, protocol string) {
	t := "invalid_request_error"
	if protocol == ProtoAnthropic {
		t = "authentication_error"
	}
	writeErr(w, protocol, http.StatusUnauthorized, t, "invalid api key")
}

// authenticate resolves the request's key and bumps last_used_at at most once a minute.
func (a *api) authenticate(r *http.Request) (keyID, deviceID string, err error) {
	key := r.Header.Get("x-api-key")
	if b, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		key = strings.TrimSpace(b)
	}
	if !strings.HasPrefix(key, "aih_key_") {
		return "", "", ErrBadKey
	}
	keyID, deviceID, err = LookupKey(r.Context(), a.d, key)
	if err != nil {
		return "", "", err
	}
	now := time.Now().UnixMilli()
	a.d.DB.SQL.ExecContext(context.WithoutCancel(r.Context()),
		`UPDATE ai_keys SET last_used_at=? WHERE id=? AND (last_used_at IS NULL OR last_used_at<?)`,
		now, keyID, now-60_000)
	return keyID, deviceID, nil
}

// ---- forwarding ----

var hopByHop = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Authorization": true,
	"Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
}

func (a *api) forward(protocol, suffix string, track bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		keyID, deviceID, err := a.authenticate(r)
		if err != nil {
			if errors.Is(err, ErrBadKey) {
				a.unauthorized(w, protocol)
			} else {
				writeErr(w, protocol, 500, "api_error", "internal error")
			}
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))
		if err != nil {
			writeErr(w, protocol, http.StatusBadRequest, "invalid_request_error", "cannot read request body")
			return
		}
		var body map[string]json.RawMessage
		var model string
		if json.Unmarshal(raw, &body) != nil || json.Unmarshal(body["model"], &model) != nil || model == "" {
			writeErr(w, protocol, http.StatusBadRequest, "invalid_request_error", "request body must be a JSON object with a model")
			return
		}
		cands, err := a.candidates(r.Context(), protocol, model)
		if err != nil {
			writeErr(w, protocol, 500, "api_error", "internal error")
			return
		}
		if len(cands) == 0 {
			t := "invalid_request_error"
			if protocol == ProtoAnthropic {
				t = "not_found_error"
			}
			writeErr(w, protocol, http.StatusNotFound, t, "unknown model")
			return
		}

		if protocol == ProtoChat && track {
			injectIncludeUsage(body)
		}
		query := ""
		if r.URL.RawQuery != "" {
			query = "?" + r.URL.RawQuery
		}

		rec := usageRec{KeyID: keyID, DeviceID: deviceID, Model: model, Protocol: protocol, Status: "error"}
		for i, c := range cands {
			last := i == len(cands)-1
			rec.ProviderID = c.ProviderID
			b, _ := json.Marshal(c.Model)
			body["model"] = b
			out, _ := json.Marshal(body)

			req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, c.BaseURL+suffix+query, bytes.NewReader(out))
			if err != nil {
				if last {
					rec.Latency = time.Since(start)
					if track {
						a.record(r.Context(), rec)
					}
					writeErr(w, protocol, http.StatusBadGateway, "api_error", "invalid upstream URL: "+c.ProviderName)
					return
				}
				continue
			}
			a.setHeaders(req, r, c)
			resp, err := upstream.Do(req)
			if err != nil {
				if r.Context().Err() != nil { // client went away
					rec.Latency = time.Since(start)
					if track {
						a.record(r.Context(), rec)
					}
					return
				}
				if last {
					rec.Latency = time.Since(start)
					if track {
						a.record(r.Context(), rec)
					}
					writeErr(w, protocol, http.StatusBadGateway, "api_error", "upstream unreachable: "+c.ProviderName)
					return
				}
				continue
			}
			if !last && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) {
				io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
				resp.Body.Close()
				continue
			}
			a.stream(w, r, resp, c, rec, start, track)
			return
		}
	}
}

// injectIncludeUsage asks an OpenAI-compatible upstream to append a usage
// chunk to a streamed chat completion (otherwise streams report no tokens).
// A client that set stream_options itself is left alone.
func injectIncludeUsage(body map[string]json.RawMessage) {
	var stream bool
	if json.Unmarshal(body["stream"], &stream) != nil || !stream {
		return
	}
	if _, ok := body["stream_options"]; ok {
		return
	}
	body["stream_options"] = json.RawMessage(`{"include_usage":true}`)
}

func (a *api) setHeaders(req, orig *http.Request, c candidate) {
	h := req.Header
	h.Set("Content-Type", "application/json")
	h.Set("Accept-Encoding", "identity")
	if v := orig.Header.Get("Accept"); v != "" {
		h.Set("Accept", v)
	}
	if c.Kind == KindAnthropic {
		h.Set("x-api-key", c.APIKey)
		v := orig.Header.Get("anthropic-version")
		if v == "" {
			v = "2023-06-01"
		}
		h.Set("anthropic-version", v)
		if v := orig.Header.Get("anthropic-beta"); v != "" {
			h.Set("anthropic-beta", v)
		}
	} else if c.APIKey != "" {
		h.Set("Authorization", "Bearer "+c.APIKey)
	}
}

// stream commits to resp: from here on there is no fallback. It copies the
// body with a flush per read while teeing it into the usage parser, then
// records usage. A mid-stream upstream failure aborts the client connection
// so the client sees the failure instead of a clean end of stream.
func (a *api) stream(w http.ResponseWriter, r *http.Request, resp *http.Response, c candidate, rec usageRec, start time.Time, track bool) {
	defer resp.Body.Close()
	isSSE := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	for k, vs := range resp.Header {
		if hopByHop[k] {
			continue
		}
		w.Header()[k] = vs
	}
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	up := &usageParser{sse: isSSE}
	var readErr, wErr error
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				wErr = werr
				break
			}
			if flusher != nil {
				flusher.Flush()
			}
			up.Write(buf[:n])
		}
		if err != nil {
			if err != io.EOF {
				readErr = err
			}
			break
		}
	}
	up.Finish()

	ok := resp.StatusCode < 400 && readErr == nil && wErr == nil && !up.SawError
	if track {
		rec.Status = "error"
		if ok {
			rec.Status = "ok"
		}
		rec.In, rec.Out = up.In, up.Out
		rec.Cost = up.cost(c.InputPrice, c.OutputPrice)
		rec.Latency = time.Since(start)
		a.record(r.Context(), rec)
	}
	if readErr != nil && r.Context().Err() == nil {
		panic(http.ErrAbortHandler)
	}
}

// ---- GET /v1/models ----

func (a *api) models(w http.ResponseWriter, r *http.Request) {
	anth := r.Header.Get("anthropic-version") != ""
	proto := ProtoChat
	if anth {
		proto = ProtoAnthropic
	}
	if _, _, err := a.authenticate(r); err != nil {
		if errors.Is(err, ErrBadKey) {
			a.unauthorized(w, proto)
		} else {
			writeErr(w, proto, 500, "api_error", "internal error")
		}
		return
	}
	rows, err := a.d.DB.SQL.QueryContext(r.Context(),
		`SELECT m.model, m.alias, p.name FROM ai_models m JOIN ai_providers p ON p.id=m.provider_id
		 WHERE p.enabled=1 AND p.kind=? ORDER BY p.priority, p.name, m.id`, kindFor(proto))
	if err != nil {
		writeErr(w, proto, 500, "api_error", "internal error")
		return
	}
	defer rows.Close()
	type entry struct{ id, owner string }
	var list []entry
	seen := map[string]bool{}
	add := func(id, owner string) {
		if id != "" && !seen[id] {
			seen[id] = true
			list = append(list, entry{id, owner})
		}
	}
	for rows.Next() {
		var model, alias, owner string
		if err := rows.Scan(&model, &alias, &owner); err != nil {
			writeErr(w, proto, 500, "api_error", "internal error")
			return
		}
		add(alias, owner)
		add(model, owner)
	}
	data := make([]map[string]any, 0, len(list))
	for _, e := range list {
		if anth {
			data = append(data, map[string]any{"type": "model", "id": e.id, "display_name": e.id, "created_at": "1970-01-01T00:00:00Z"})
		} else {
			data = append(data, map[string]any{"id": e.id, "object": "model", "created": 0, "owned_by": e.owner})
		}
	}
	if anth {
		resp := map[string]any{"data": data, "has_more": false, "first_id": nil, "last_id": nil}
		if len(list) > 0 {
			resp["first_id"], resp["last_id"] = list[0].id, list[len(list)-1].id
		}
		writeJSON(w, resp)
		return
	}
	writeJSON(w, map[string]any{"object": "list", "data": data})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
