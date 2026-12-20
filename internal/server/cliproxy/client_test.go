package cliproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/store"
)

type rec struct{ Method, Path, Query, Auth, Body string }

type fake struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []rec
}

func newFake(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) *fake {
	f := &fake{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, rec{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), string(b)})
		f.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fake) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.reqs) }

func TestPutClientKeysRejectsEmpty(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"status":"ok"}`)) })
	c := New(f.URL, "mk", nil)
	if err := c.PutClientKeys(context.Background(), nil); !errors.Is(err, ErrEmptyKeys) {
		t.Fatalf("err=%v", err)
	}
	if f.count() != 0 {
		t.Fatalf("requests=%d", f.count())
	}
	if err := c.PutClientKeys(context.Background(), []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if f.reqs[0].Method != "PUT" || f.reqs[0].Path != "/v0/management/api-keys" || f.reqs[0].Body != `["a","b"]` {
		t.Fatalf("%+v", f.reqs[0])
	}
}

func TestManagementUnauthorizedNoRetry(t *testing.T) {
	for _, code := range []int{401, 403} {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			w.Write([]byte(`{"error":"invalid management key"}`))
		})
		_, err := New(f.URL, "bad", nil).ListProviderKeys(context.Background(), "claude")
		if !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("%d: err=%v", code, err)
		}
		if f.count() != 1 {
			t.Fatalf("%d: requests=%d", code, f.count())
		}
	}
}

func TestNotConfigured(t *testing.T) {
	c := New("", "", nil)
	if _, err := c.ListCredentials(context.Background()); !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
	if err := c.Healthy(context.Background()); !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
}

func TestManagementSendsBearer(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/credentials"):
			w.Write([]byte(`{"files":[]}`))
		case strings.HasSuffix(r.URL.Path, "/usage-queue"):
			w.Write([]byte(`[]`))
		case strings.HasSuffix(r.URL.Path, "/oauth-model-alias"):
			w.Write([]byte(`{"oauth-model-alias":null}`))
		case strings.HasSuffix(r.URL.Path, "-auth-url"):
			w.Write([]byte(`{"status":"ok","state":"s","url":"u"}`))
		case strings.HasSuffix(r.URL.Path, "-api-key"), strings.HasSuffix(r.URL.Path, "/openai-compatibility"):
			w.Write([]byte(`{}`))
		default:
			w.Write([]byte(`{"status":"ok"}`))
		}
	})
	c, ctx := New(f.URL, "mk-123", nil), context.Background()
	c.PutClientKeys(ctx, []string{"a"})
	c.ListProviderKeys(ctx, "gemini")
	c.PutProviderKeys(ctx, "openai-compat", nil)
	c.AuthURL(ctx, "claude")
	c.SubmitCallback(ctx, "claude", "s", "http://localhost/x")
	c.AuthStatus(ctx, "s")
	c.CancelAuth(ctx, "s")
	c.ListCredentials(ctx)
	c.DeleteCredential(ctx, "x.json")
	c.SetCredentialDisabled(ctx, "x.json", true)
	c.RefreshCredential(ctx, "x.json")
	c.GetAliases(ctx)
	c.PutAliases(ctx, nil)
	c.PopUsage(ctx, 5)
	if f.count() != 14 {
		t.Fatalf("requests=%d", f.count())
	}
	for _, r := range f.reqs {
		if r.Auth != "Bearer mk-123" {
			t.Errorf("%s %s auth=%q", r.Method, r.Path, r.Auth)
		}
	}
}

func TestHealthyAndModelsUseNoManagementKey(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Write([]byte(`{"object":"list","data":[{"id":"gpt-mock","object":"model","owned_by":"mock"}]}`))
			return
		}
		w.Write([]byte(`{"status":"ok"}`))
	})
	c := New(f.URL, "mk", nil)
	if err := c.Healthy(context.Background()); err != nil {
		t.Fatal(err)
	}
	ms, err := c.Models(context.Background(), "aih_key_x")
	if err != nil || len(ms) != 1 || ms[0] != (Model{ID: "gpt-mock", OwnedBy: "mock"}) {
		t.Fatalf("%v %v", ms, err)
	}
	if f.reqs[0].Auth != "" || f.reqs[1].Auth != "Bearer aih_key_x" {
		t.Fatalf("%+v", f.reqs)
	}
}

const usageExample = `[{"timestamp":"2026-12-20T18:43:28.564232566+08:00","latency_ms":42,"ttft_ms":0,"source":"upstream-secret","auth_index":"b63558b7984b03a1",
 "client_ip":"172.17.0.1","tokens":{"input_tokens":11,"output_tokens":3,"reasoning_tokens":2,"cached_tokens":0,"cache_read_tokens":5,"cache_read_tokens_present":true,"cache_creation_tokens":7,"total_tokens":14},
 "failed":true,"generate":true,"stream":false,"fail":{"status_code":429,"body":""},
 "provider":"openai-compatible-mock","model":"mock-model","alias":"gpt-mock","api_key":"sk-dev-one",
 "request_id":"01a2930c-a2b3","execution_id":"665c670f"},
 {"timestamp":"2026-12-20T18:43:29Z","fail":{"state_only":true},"request_id":"skip-me"}]`

func TestPopUsageParsesRecord(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(usageExample)) })
	recs, err := New(f.URL, "mk", nil).PopUsage(context.Background(), 500)
	if err != nil {
		t.Fatal(err)
	}
	if f.reqs[0].Path != "/v0/management/usage-queue" || f.reqs[0].Query != "count=500" {
		t.Fatalf("%+v", f.reqs[0])
	}
	if len(recs) != 1 {
		t.Fatalf("state_only not skipped: %d", len(recs))
	}
	r := recs[0]
	want := UsageRecord{RequestID: "01a2930c-a2b3", ExecutionID: "665c670f", Provider: "openai-compatible-mock", Model: "mock-model", Alias: "gpt-mock",
		APIKey: "sk-dev-one", Timestamp: r.Timestamp, LatencyMS: 42, Failed: true, InputTokens: 11, OutputTokens: 3,
		CacheReadTokens: 5, CacheCreationTokens: 7, ReasoningTokens: 2}
	if r != want {
		t.Fatalf("got %+v", r)
	}
	if !r.Timestamp.Equal(time.Date(2026, 12, 20, 10, 43, 28, 564232566, time.UTC)) {
		t.Fatalf("ts %v", r.Timestamp)
	}
	if strings.Contains(fmt.Sprintf("%+v", recs), "upstream-secret") {
		t.Fatal("source leaked into UsageRecord")
	}
}

func TestAuthFlow(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v0/management/codex-auth-url":
			w.Write([]byte(`{"status":"ok","state":"st1","url":"https://auth.example/authorize?state=st1"}`))
		case "/v0/management/get-auth-status":
			switch r.URL.Query().Get("state") {
			case "w":
				w.Write([]byte(`{"status":"wait"}`))
			case "o":
				w.Write([]byte(`{"status":"ok"}`))
			default:
				w.Write([]byte(`{"status":"error","error":"unknown or expired state"}`))
			}
		default:
			w.Write([]byte(`{"status":"ok"}`))
		}
	})
	c, ctx := New(f.URL, "mk", nil), context.Background()
	u, st, err := c.AuthURL(ctx, "codex")
	if err != nil || st != "st1" || !strings.HasPrefix(u, "https://auth.example/") {
		t.Fatalf("%q %q %v", u, st, err)
	}
	if f.reqs[0].Path != "/v0/management/codex-auth-url" || f.reqs[0].Query != "" {
		t.Fatalf("%+v", f.reqs[0])
	}
	if err := c.SubmitCallback(ctx, "codex", "st1", "http://localhost:1455/auth/callback?code=c&state=st1"); err != nil {
		t.Fatal(err)
	}
	cb := f.reqs[1]
	if cb.Method != "POST" || cb.Path != "/v0/management/oauth-callback" ||
		!strings.Contains(cb.Body, `"redirect_url":"http://localhost:1455/auth/callback?code=c\u0026state=st1"`) {
		t.Fatalf("%+v", cb)
	}
	for state, want := range map[string]string{"w": "wait", "o": "ok", "x": "error"} {
		s, msg, err := c.AuthStatus(ctx, state)
		if err != nil || s != want || (want == "error" && msg == "") {
			t.Fatalf("%s: %q %q %v", state, s, msg, err)
		}
	}
	if err := c.CancelAuth(ctx, "st1"); err != nil {
		t.Fatal(err)
	}
	last := f.reqs[len(f.reqs)-1]
	if last.Method != "DELETE" || last.Path != "/v0/management/oauth-session" || last.Query != "state=st1" {
		t.Fatalf("%+v", last)
	}
	if _, _, err := c.AuthURL(ctx, "nope"); err == nil {
		t.Fatal("unknown provider accepted")
	}
}

func TestSubmitCallbackError(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte(`{"status":"error","error":"unknown or expired state"}`))
	})
	err := New(f.URL, "mk", nil).SubmitCallback(context.Background(), "claude", "s", "http://x")
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 404 || se.Msg != "unknown or expired state" {
		t.Fatalf("%v", err)
	}
}

func TestProviderKeysRoundTrip(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/v0/management/claude-api-key":
			w.Write([]byte(`{"claude-api-key":[{"api-key":"sk-ant","base-url":"","proxy-url":"","models":[{"name":"m","alias":"a"}],"auth-index":"x"}]}`))
		case r.Method == "GET" && r.URL.Path == "/v0/management/openai-compatibility":
			w.Write([]byte(`{"openai-compatibility":[{"name":"mock","base-url":"http://h/v1","api-key-entries":[{"api-key":"up","auth-index":"i"}],"models":[{"name":"mm","alias":"gm"}]}]}`))
		default:
			w.Write([]byte(`{"status":"ok"}`))
		}
	})
	c, ctx := New(f.URL, "mk", nil), context.Background()
	ks, err := c.ListProviderKeys(ctx, "claude")
	if err != nil || len(ks) != 1 || ks[0].APIKey != "sk-ant" || ks[0].Models[0] != (Alias{Name: "m", Alias: "a"}) {
		t.Fatalf("%+v %v", ks, err)
	}
	oc, err := c.ListProviderKeys(ctx, "openai-compat")
	if err != nil || oc[0].Name != "mock" || oc[0].APIKey != "up" || oc[0].BaseURL != "http://h/v1" {
		t.Fatalf("%+v %v", oc, err)
	}
	if err := c.PutProviderKeys(ctx, "openai-compat", oc); err != nil {
		t.Fatal(err)
	}
	put := f.reqs[len(f.reqs)-1]
	if put.Method != "PUT" || put.Body != `[{"name":"mock","base-url":"http://h/v1","api-key-entries":[{"api-key":"up"}],"models":[{"name":"mm","alias":"gm"}]}]` {
		t.Fatalf("%+v", put)
	}
	if err := c.PutProviderKeys(ctx, "bogus", nil); err == nil {
		t.Fatal("bogus kind accepted")
	}
}

func TestListCredentialsMergesV8(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"files":[{"name":"claude-me.json","provider":"claude","label":"me","email":"me@x","status":"active","disabled":false,
		 "requires_sign_in":true,"access_token_expires_at":"2026-12-20T10:00:00Z","path":"/root/secret/path"}]}`))
	})
	cs, err := New(f.URL, "mk", nil).ListCredentials(context.Background())
	if err != nil || len(cs) != 1 {
		t.Fatalf("%v %v", cs, err)
	}
	if f.reqs[0].Path != "/v8/management/credentials" {
		t.Fatalf("%+v", f.reqs[0])
	}
	c := cs[0]
	if !c.NeedsSignIn || c.ExpiresAt == nil || c.ExpiresAt.Hour() != 10 || c.Email != "me@x" || c.Name != "claude-me.json" {
		t.Fatalf("%+v", c)
	}
}

func TestUnreachable(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	start := time.Now()
	err := New("http://"+addr, "mk", nil).PutClientKeys(context.Background(), []string{"a"})
	if !errors.Is(err, ErrUnreachable) || time.Since(start) > 5500*time.Millisecond {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
}

func newDB(t *testing.T) (*store.DB, crypto.Box) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.SQL.Close() })
	return db, crypto.Box{Key: make([]byte, 32)}
}

func TestSecretStable(t *testing.T) {
	db, box := newDB(t)
	ctx := context.Background()
	a, err := Secret(ctx, db, box, "internal_key")
	if err != nil || !strings.HasPrefix(a, "aih_key_") {
		t.Fatalf("%q %v", a, err)
	}
	b, _ := Secret(ctx, db, box, "internal_key")
	if a != b {
		t.Fatal("not stable")
	}
	var raw string
	db.SQL.QueryRow(`SELECT value_enc FROM secrets WHERE name='internal_key'`).Scan(&raw)
	if raw == "" || raw == a || strings.Contains(raw, a) {
		t.Fatalf("not encrypted: %q", raw)
	}
	m, err := Secret(ctx, db, box, "management_key")
	if err != nil || len(m) != 43 || strings.HasPrefix(m, "aih_") {
		t.Fatalf("%q %v", m, err)
	}
	if _, err := Secret(ctx, db, box, "nope"); err == nil {
		t.Fatal("unknown name accepted")
	}
}

func TestSecretConcurrentFirstCall(t *testing.T) {
	db, box := newDB(t)
	var wg sync.WaitGroup
	vals := make([]string, 8)
	for i := range vals {
		wg.Add(1)
		go func() {
			defer wg.Done()
			vals[i], _ = Secret(context.Background(), db, box, "management_key")
		}()
	}
	wg.Wait()
	for _, v := range vals {
		if v == "" || v != vals[0] {
			t.Fatalf("diverged: %v", vals)
		}
	}
}

func TestPopUsageUsesCompleteBreakdown(t *testing.T) {
	body := `[{"timestamp":"2026-12-20T10:00:00Z","tokens":{"input_tokens":100,"output_tokens":3,"cache_read_tokens":40,"cache_creation_tokens":10},
	 "token_breakdown":{"quality":"complete","input":{"total_tokens":100,"uncached_tokens":50,"cache_read_tokens":40,"cache_write_tokens":10}},
	 "endpoint":"POST /v1/messages","execution_id":"e1"},
	 {"timestamp":"2026-12-20T10:00:00Z","tokens":{"input_tokens":9},"token_breakdown":{"quality":"partial","input":{"uncached_tokens":1}},"execution_id":"e2"}]`
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) })
	recs, err := New(f.URL, "mk", nil).PopUsage(context.Background(), 5)
	if err != nil || len(recs) != 2 {
		t.Fatal(err, recs)
	}
	if recs[0].InputTokens != 50 || recs[0].CacheReadTokens != 40 || recs[0].CacheCreationTokens != 10 || recs[0].Endpoint != "POST /v1/messages" {
		t.Fatalf("%+v", recs[0])
	}
	if recs[1].InputTokens != 9 {
		t.Fatalf("partial breakdown must fall back: %+v", recs[1])
	}
}
