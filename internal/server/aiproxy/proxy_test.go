package aiproxy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johannSo/Peek/internal/server/cliproxy"
)

func (e *env) do(method, path, body string, hdr map[string]string) *http.Response {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp
}

func (e *env) bearer() map[string]string {
	return map[string]string{"Authorization": "Bearer " + e.key}
}

func readBody(t *testing.T, r *http.Response) string {
	t.Helper()
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

func TestProxyRejectsUnknownKey(t *testing.T) {
	e := newEnv(t)
	e.useSidecar("http://127.0.0.1:1")
	for _, hdr := range []map[string]string{
		nil,
		{"Authorization": "Bearer peek_key_nope"},
		{"x-api-key": "peek_key_nope"},
		{"x-goog-api-key": "peek_key_nope"},
		{"Authorization": "Bearer not-ours"},
	} {
		resp := e.do("POST", "/v1/chat/completions", `{}`, hdr)
		var m struct {
			Error struct{ Message, Type string }
		}
		body := readBody(t, resp)
		json.Unmarshal([]byte(body), &m)
		if resp.StatusCode != 401 || m.Error.Message == "" || m.Error.Type == "" {
			t.Fatalf("%v: %d %s", hdr, resp.StatusCode, body)
		}
	}
}

func TestProxyAnthropicErrorShape(t *testing.T) {
	e := newEnv(t)
	resp := e.do("POST", "/v1/messages", `{}`, map[string]string{"x-api-key": "peek_key_nope"})
	var m struct {
		Type  string
		Error struct{ Type, Message string }
	}
	body := readBody(t, resp)
	json.Unmarshal([]byte(body), &m)
	if resp.StatusCode != 401 || m.Type != "error" || m.Error.Type != "authentication_error" || m.Error.Message == "" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	resp = e.do("POST", "/v1/messages/count_tokens", `{}`, nil)
	if body := readBody(t, resp); !strings.Contains(body, `"type":"error"`) {
		t.Fatalf("count_tokens shape: %s", body)
	}
}

func TestProxyNotConfigured(t *testing.T) {
	e := newEnv(t)
	resp := e.do("POST", "/v1/chat/completions", `{}`, e.bearer())
	body := readBody(t, resp)
	if resp.StatusCode != 503 || !strings.Contains(body, "AI proxy not configured") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	resp = e.do("POST", "/v1/messages", `{}`, e.bearer())
	body = readBody(t, resp)
	if resp.StatusCode != 503 || !strings.Contains(body, `"type":"error"`) || !strings.Contains(body, "AI proxy not configured") {
		t.Fatalf("anthropic: %d %s", resp.StatusCode, body)
	}
}

func TestProxySidecarDown(t *testing.T) {
	e := newEnv(t)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	e.d.AI = cliproxy.New("http://"+addr, "mk", nil)
	start := time.Now()
	resp := e.do("GET", "/v1/models", "", e.bearer())
	body := readBody(t, resp)
	if resp.StatusCode != 503 || time.Since(start) > 2*time.Second || !strings.Contains(body, `"error"`) {
		t.Fatalf("%d in %v: %s", resp.StatusCode, time.Since(start), body)
	}
}

func TestProxyForwardsQueryAndKey(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	var got *http.Request
	var gotBody string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got, gotBody = r, string(b)
		mu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("X-CPA-Trace-Id", "tr1")
		io.WriteString(w, `{"ok":true}`)
	}))
	defer up.Close()
	e.useSidecar(up.URL)

	for _, p := range []string{"/v1/chat/completions?stream=false&a=b%20c", "/v1beta/models/gemini:generateContent?alt=sse"} {
		resp := e.do("POST", p, `{"model":"x"}`, map[string]string{
			"Authorization": "Bearer " + e.key, "anthropic-version": "2023-06-01", "Content-Type": "application/json"})
		if body := readBody(t, resp); resp.StatusCode != 200 || body != `{"ok":true}` {
			t.Fatalf("%s: %d %s", p, resp.StatusCode, body)
		}
		if resp.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("CORS header leaked")
		}
		if resp.Header.Get("X-CPA-Trace-Id") != "tr1" {
			t.Fatal("trace id dropped")
		}
		mu.Lock()
		if got.URL.RequestURI() != p || got.Header.Get("Authorization") != "Bearer "+e.key ||
			got.Header.Get("anthropic-version") != "2023-06-01" || gotBody != `{"model":"x"}` || got.Method != "POST" {
			t.Fatalf("upstream saw %s %s auth=%q body=%q", got.Method, got.URL.RequestURI(), got.Header.Get("Authorization"), gotBody)
		}
		mu.Unlock()
	}

	// x-api-key and x-goog-api-key authenticate too, and are forwarded as-is.
	for _, h := range []string{"x-api-key", "x-goog-api-key"} {
		resp := e.do("GET", "/v1/models", "", map[string]string{h: e.key})
		readBody(t, resp)
		mu.Lock()
		if resp.StatusCode != 200 || got.Header.Get(h) != e.key {
			t.Fatalf("%s: %d %q", h, resp.StatusCode, got.Header.Get(h))
		}
		mu.Unlock()
	}

	// Non-/v1 paths are not proxied.
	resp := e.do("GET", "/v0/management/api-keys", "", e.bearer())
	readBody(t, resp)
	if resp.StatusCode == 200 {
		t.Fatal("management path reachable")
	}
}

func TestProxyStreamsAndPassesEncoding(t *testing.T) {
	e := newEnv(t)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("data: hello\n\n"))
	zw.Close()
	chunks := [][]byte{gz.Bytes()[:5], gz.Bytes()[5:12], gz.Bytes()[12:]}
	// The upstream holds back everything after the first chunk until the test
	// has read that chunk through the proxy, proving the stream is flushed
	// without relying on timing.
	firstRead := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(200)
		for i, c := range chunks {
			w.Write(c)
			w.(http.Flusher).Flush()
			if i == 0 {
				select {
				case <-firstRead:
				case <-r.Context().Done():
					return
				case <-time.After(10 * time.Second):
					return
				}
			}
		}
	}))
	defer up.Close()
	e.useSidecar(up.URL)

	h := e.bearer()
	h["Accept-Encoding"] = "gzip"
	resp := e.do("POST", "/v1/messages", `{}`, h)
	defer resp.Body.Close()
	buf := make([]byte, 64)
	n, err := resp.Body.Read(buf)
	if err != nil || n == 0 {
		t.Fatalf("first read: %d %v", n, err)
	}
	close(firstRead)
	rest, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the rest of the stream: %v", err)
	}
	if got := append(buf[:n:n], rest...); !bytes.Equal(got, gz.Bytes()) {
		t.Fatalf("body differs: %x vs %x", got, gz.Bytes())
	}
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding=%q", resp.Header.Get("Content-Encoding"))
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("CORS header leaked")
	}
}

func TestProxyUpdatesLastUsed(t *testing.T) {
	e := newEnv(t)
	e.d.DB.SQL.Exec(`UPDATE ai_keys SET last_used_at=NULL`)
	resp := e.do("GET", "/v1/models", "", e.bearer()) // 503, but the key was valid
	readBody(t, resp)
	var last *int64
	e.d.DB.SQL.QueryRow(`SELECT last_used_at FROM ai_keys WHERE device_id='d1'`).Scan(&last)
	if last == nil {
		t.Fatal("last_used_at not set")
	}
}

func TestProxyAllowList(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	var seen []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.RequestURI())
		mu.Unlock()
		io.WriteString(w, `{"ok":true}`)
	}))
	defer up.Close()
	e.useSidecar(up.URL)

	for _, p := range []string{
		"/v1/tunnel", "/v1/tunnel/x", "/v1/", "/v1/unknown", "/v1/models/", "/v1beta/", "/v1beta/other",
		"/v1/../v0/management/config", "/v1/./models", "/v1//models", "/v1/models/..",
		"/v1/%2e%2e/v0/management/config", "/v1/%2E%2E/v0/management/config", "/v1/models%2f..%2f..%2fv0",
		"/v1beta/models/%2e%2e/x", "/v1/images/%2e%2e/tunnel", "/v1/images/",
	} {
		for _, hdr := range []map[string]string{e.bearer(), nil} { // before key validation
			resp := e.do("GET", p, "", hdr)
			body := readBody(t, resp)
			if resp.StatusCode != 404 || !strings.Contains(body, `"error"`) {
				t.Fatalf("%s: %d %s", p, resp.StatusCode, body)
			}
		}
	}
	// Anthropic-shaped for the messages family.
	resp := e.do("POST", "/v1/messages/../tunnel", `{}`, e.bearer())
	if body := readBody(t, resp); resp.StatusCode != 404 || !strings.Contains(body, `"type":"error"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	mu.Lock()
	if len(seen) != 0 {
		t.Fatalf("sidecar saw %v", seen)
	}
	seen = nil
	mu.Unlock()

	for _, p := range []string{
		"/v1/models", "/v1/chat/completions", "/v1/completions", "/v1/messages", "/v1/messages/count_tokens",
		"/v1/responses", "/v1/responses/compact", "/v1/images/generations", "/v1beta/models", "/v1beta/models/gemini-x:generateContent?alt=sse",
	} {
		resp := e.do("POST", p, `{}`, e.bearer())
		if body := readBody(t, resp); resp.StatusCode != 200 || body != `{"ok":true}` {
			t.Fatalf("%s: %d %s", p, resp.StatusCode, body)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 10 {
		t.Fatalf("sidecar saw %v", seen)
	}
}
