package aiproxy

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeQueue serves /usage-queue from a list of canned records (JSON objects).
type fakeQueue struct {
	*httptest.Server
	mu    sync.Mutex
	queue []string
	calls int
}

func newFakeQueue(t *testing.T) *fakeQueue {
	f := &fakeQueue{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !strings.HasSuffix(r.URL.Path, "/usage-queue") {
			w.Write([]byte(`{}`))
			return
		}
		f.calls++
		n, _ := strconv.Atoi(r.URL.Query().Get("count"))
		if n > len(f.queue) {
			n = len(f.queue)
		}
		w.Write([]byte("[" + strings.Join(f.queue[:n], ",") + "]"))
		f.queue = f.queue[n:]
	}))
	t.Cleanup(f.Close)
	return f
}

func rec(key, exec, req, model, alias string) string {
	return fmt.Sprintf(`{"timestamp":"2026-12-20T10:00:00Z","latency_ms":12,"source":"SECRET-UPSTREAM","tokens":{"input_tokens":100,"output_tokens":50},
	"failed":false,"provider":"claude","model":%q,"alias":%q,"endpoint":"POST /v1/messages","api_key":%q,"request_id":%q,"execution_id":%q}`,
		model, alias, key, req, exec)
}

func countUsage(t *testing.T, e *env, where string, args ...any) int {
	t.Helper()
	var n int
	if err := e.d.DB.SQL.QueryRow(`SELECT COUNT(*) FROM usage WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestUsagePollerAttributesDevice(t *testing.T) {
	e := newEnv(t)
	f := newFakeQueue(t)
	internal := e.useSidecar(f.URL)
	e.d.DB.SQL.Exec(`INSERT INTO ai_prices(model,input_price,output_price) VALUES('sonnet-alias',10,20)`)
	f.queue = []string{
		rec(e.key, "x1", "r1", "claude-sonnet-5-5", "sonnet-alias"),
		rec(internal, "x2", "r2", "claude-sonnet-5-5", ""),
		rec("peek_key_unknown", "x3", "r3", "m", ""),
	}
	if err := PollUsage(context.Background(), e.d); err != nil {
		t.Fatal(err)
	}
	var dev, keyID sql.NullString
	var model, proto, status, provider string
	var cost float64
	var ts int64
	err := e.d.DB.SQL.QueryRow(`SELECT device_id,key_id,model,protocol,status,provider,cost,ts FROM usage WHERE execution_id='x1'`).
		Scan(&dev, &keyID, &model, &proto, &status, &provider, &cost, &ts)
	if err != nil {
		t.Fatal(err)
	}
	if dev.String != "d1" || !keyID.Valid || model != "sonnet-alias" || proto != "POST /v1/messages" || status != "ok" || provider != "claude" {
		t.Fatalf("%v %v %s %s %s %s", dev, keyID, model, proto, status, provider)
	}
	if want := (100*10.0 + 50*20.0) / 1e6; cost != want {
		t.Fatalf("cost %v want %v", cost, want)
	}
	if ts != 1797760800000 {
		t.Fatalf("ts %d", ts)
	}
	for _, x := range []string{"x2", "x3"} {
		if countUsage(t, e, `execution_id=? AND device_id IS NULL`, x) != 1 {
			t.Fatalf("%s should have NULL device", x)
		}
	}
	if countUsage(t, e, `key_id IS NULL AND execution_id IN ('x2','x3')`) != 2 {
		t.Fatal("internal/unknown keys should have NULL key_id")
	}
	var leaked int
	e.d.DB.SQL.QueryRow(`SELECT COUNT(*) FROM usage WHERE CAST(provider||model||protocol||COALESCE(request_id,'') AS TEXT) LIKE '%SECRET-UPSTREAM%'`).Scan(&leaked)
	if leaked != 0 {
		t.Fatal("source leaked")
	}
}

func TestUsagePollerDedupes(t *testing.T) {
	e := newEnv(t)
	f := newFakeQueue(t)
	e.useSidecar(f.URL)
	f.queue = []string{rec(e.key, "x1", "r1", "m", ""), rec(e.key, "x1", "r1", "m", ""), rec(e.key, "x2", "r1", "m", "")}
	ctx := context.Background()
	if err := PollUsage(ctx, e.d); err != nil {
		t.Fatal(err)
	}
	f.queue = []string{rec(e.key, "x1", "r1", "m", "")}
	if err := PollUsage(ctx, e.d); err != nil {
		t.Fatal(err)
	}
	if n := countUsage(t, e, `1=1`); n != 2 {
		t.Fatalf("rows %d, want 2 (same request_id, different execution_id keeps both)", n)
	}
}

func TestUsagePollerDrainsBatches(t *testing.T) {
	e := newEnv(t)
	f := newFakeQueue(t)
	e.useSidecar(f.URL)
	for i := 0; i < 503; i++ {
		f.queue = append(f.queue, rec(e.key, fmt.Sprintf("x%d", i), "r", "m", ""))
	}
	if err := PollUsage(context.Background(), e.d); err != nil {
		t.Fatal(err)
	}
	if n := countUsage(t, e, `1=1`); n != 503 {
		t.Fatalf("rows %d", n)
	}
	if f.calls != 2 {
		t.Fatalf("pops %d, want 2", f.calls)
	}
}

func TestUsagePollerRetriesFailedInsert(t *testing.T) {
	e := newEnv(t)
	f := newFakeQueue(t)
	e.useSidecar(f.URL)
	f.queue = []string{rec(e.key, "x1", "r1", "m", "")}
	e.d.DB.SQL.Exec(`ALTER TABLE usage RENAME TO usage_off`)
	if err := PollUsage(context.Background(), e.d); err == nil {
		t.Fatal("want insert error")
	}
	e.d.DB.SQL.Exec(`ALTER TABLE usage_off RENAME TO usage`)
	if err := PollUsage(context.Background(), e.d); err != nil {
		t.Fatal(err)
	}
	if n := countUsage(t, e, `execution_id='x1'`); n != 1 {
		t.Fatalf("rows %d: popped record lost", n)
	}
}

func TestUsageAPIExtraColumns(t *testing.T) {
	e := newEnv(t)
	e.d.DB.SQL.Exec(`INSERT INTO usage(id,ts,model,provider,input_tokens,cache_read_tokens,cache_creation_tokens,status)
		VALUES('u1',strftime('%s','now')*1000,'m','claude',1,7,9,'ok')`)
	code, m, _ := e.api("GET", "/api/ai/usage?groupBy=model", "")
	if code != 200 {
		t.Fatal(code)
	}
	row := m["rows"].([]any)[0].(map[string]any)
	if row["provider"] != "claude" || row["cacheReadTokens"] != 7.0 || row["cacheCreationTokens"] != 9.0 {
		t.Fatalf("%v", row)
	}
}

func TestRunUsageLogsRejectedKeyOnce(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	f.status = 401
	e.useSidecar(f.URL)

	var buf syncBuf
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	old := usagePollEvery
	usagePollEvery = 2 * time.Millisecond
	defer func() { usagePollEvery = old }()

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	RunUsage(ctx, e.d) // returns when ctx ends, after ~70 ticks
	if n := strings.Count(buf.String(), "usage poll"); n != 1 {
		t.Fatalf("logged %d times:\n%s", n, buf.String())
	}
	if n := f.mgmtCount(); n != 1 {
		t.Fatalf("latched poller contacted the sidecar %d times", n)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
