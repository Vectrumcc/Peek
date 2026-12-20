package aiproxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/cliproxy"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/events"
	"github.com/johannSo/ai-head/internal/server/store"
)

type env struct {
	t   *testing.T
	d   *deps.Deps
	srv *httptest.Server
	key string // device d1's aih_key_
}

// newEnv builds hub deps with one device (d1) and its key. d.AI is nil.
func newEnv(t *testing.T) *env {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.SQL.Close() })
	d := &deps.Deps{DB: db, Box: crypto.Box{Key: make([]byte, 32)}, Events: events.New(),
		Activity: activity.New(db), PublicURL: func(*http.Request) string { return "" }}
	r := chi.NewRouter()
	Mount(r, d)
	MountProxy(r, d)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	db.SQL.Exec(`INSERT INTO devices(id,name,token_hash,created_at) VALUES('d1','laptop','h',1)`)
	key, err := DeviceKey(context.Background(), d, "d1")
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, d: d, srv: srv, key: key}
}

func (e *env) api(method, path, body string) (int, map[string]any, []any) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	var l []any
	if json.Unmarshal(raw, &m) != nil {
		json.Unmarshal(raw, &l)
	}
	return resp.StatusCode, m, l
}

// fakeMgmt is a fake CLIProxyAPI management server that records key PUTs.
type fakeMgmt struct {
	*httptest.Server
	mu     sync.Mutex
	puts   [][]string
	all    int
	status int // 0 = 200
}

func newFakeMgmt(t *testing.T, status int) *fakeMgmt {
	f := &fakeMgmt{status: status}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/healthz" {
			io.WriteString(w, `{"status":"ok"}`)
			return
		}
		f.all++ // management requests only
		if f.status != 0 {
			w.WriteHeader(f.status)
			io.WriteString(w, `{"error":"invalid management key"}`)
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/v0/management/api-keys" {
			var keys []string
			json.NewDecoder(r.Body).Decode(&keys)
			f.puts = append(f.puts, keys)
		}
		io.WriteString(w, `{"status":"ok"}`)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeMgmt) last() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.puts) == 0 {
		return nil
	}
	return f.puts[len(f.puts)-1]
}

func (f *fakeMgmt) requests() int { f.mu.Lock(); defer f.mu.Unlock(); return f.all }

func (e *env) useSidecar(url string) string {
	e.t.Helper()
	internal, err := cliproxy.Secret(context.Background(), e.d.DB, e.d.Box, "internal_key")
	if err != nil {
		e.t.Fatal(err)
	}
	e.d.AI = cliproxy.New(url, "mk", nil)
	return internal
}
