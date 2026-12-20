package aiproxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func sorted(s []string) []string { s = slices.Clone(s); slices.Sort(s); return s }

func eventually(t *testing.T, d time.Duration, what string, f func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout: %s", what)
}

func TestSyncAlwaysIncludesInternalKey(t *testing.T) {
	e := newEnv(t)
	e.d.DB.SQL.Exec(`DELETE FROM ai_keys`)
	f := newFakeMgmt(t, 0)
	internal := e.useSidecar(f.URL)
	ctx := context.Background()

	if err := SyncKeys(ctx, e.d); err != nil {
		t.Fatal(err)
	}
	if got := f.last(); !slices.Equal(got, []string{internal}) {
		t.Fatalf("no keys: %v", got)
	}

	_, k1, _ := e.api("POST", "/api/ai/keys", `{"name":"a"}`)
	_, k2, _ := e.api("POST", "/api/ai/keys", `{"name":"b"}`)
	if err := SyncKeys(ctx, e.d); err != nil {
		t.Fatal(err)
	}
	want := sorted([]string{internal, k1["key"].(string), k2["key"].(string)})
	if got := sorted(f.last()); !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}

	e.d.DB.SQL.Exec(`DELETE FROM ai_keys`)
	if err := SyncKeys(ctx, e.d); err != nil {
		t.Fatal(err)
	}
	if got := f.last(); !slices.Equal(got, []string{internal}) {
		t.Fatalf("after delete: %v", got)
	}
}

func TestSyncSkipsKeysWithoutStoredSecret(t *testing.T) {
	e := newEnv(t)
	f := newFakeMgmt(t, 0)
	internal := e.useSidecar(f.URL)
	e.d.DB.SQL.Exec(`INSERT INTO ai_keys(id,name,key_hash,key_enc,created_at) VALUES('x','legacy','hh','',1)`)
	if err := SyncKeys(context.Background(), e.d); err != nil {
		t.Fatal(err)
	}
	if got := f.last(); len(got) != 2 || got[0] != internal || slices.Contains(got, "") {
		t.Fatalf("%v", got)
	}
}

func TestKickAfterKeyDelete(t *testing.T) {
	e := newEnv(t)
	f := newFakeMgmt(t, 0)
	internal := e.useSidecar(f.URL)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { RunSync(ctx, e.d); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, 2*time.Second, "initial sync", func() bool { return len(f.last()) == 2 })

	_, k, _ := e.api("POST", "/api/ai/keys", `{"name":"ci"}`)
	key := k["key"].(string)
	eventually(t, time.Second, "key synced", func() bool { return slices.Contains(f.last(), key) })

	if c, _, _ := e.api("DELETE", "/api/ai/keys/"+k["id"].(string), ""); c != 204 {
		t.Fatal(c)
	}
	eventually(t, time.Second, "delete synced", func() bool {
		l := f.last()
		return !slices.Contains(l, key) && slices.Contains(l, internal)
	})
}

func TestKickAfterDeviceNotify(t *testing.T) {
	e := newEnv(t)
	f := newFakeMgmt(t, 0)
	e.useSidecar(f.URL)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { RunSync(ctx, e.d); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, 2*time.Second, "initial sync", func() bool { return len(f.last()) == 2 })

	e.d.DB.SQL.Exec(`DELETE FROM devices WHERE id='d1'`) // cascades the device key
	e.d.Events.Notify("d1")
	eventually(t, time.Second, "revoke synced", func() bool { return len(f.last()) == 1 })
}

func TestDeviceKeySyncedOnCreate(t *testing.T) {
	e := newEnv(t)
	f := newFakeMgmt(t, 0)
	e.useSidecar(f.URL)
	e.d.DB.SQL.Exec(`INSERT INTO devices(id,name,token_hash,created_at) VALUES('d2','phone','h2',1)`)
	key, err := DeviceKey(context.Background(), e.d, "d2")
	if err != nil {
		t.Fatal(err)
	}
	// Synchronous: the PUT already happened when DeviceKey returned.
	if !slices.Contains(f.last(), key) {
		t.Fatalf("key not synced: %v", f.last())
	}
	n := f.requests()
	if _, err := DeviceKey(context.Background(), e.d, "d2"); err != nil || f.requests() != n {
		t.Fatalf("existing key must not sync again (err=%v)", err)
	}
}

func TestSyncStopsOnUnauthorized(t *testing.T) {
	e := newEnv(t)
	f := newFakeMgmt(t, 401)
	e.useSidecar(f.URL)
	old := retryEvery
	retryEvery = 50 * time.Millisecond
	t.Cleanup(func() { retryEvery = old })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { RunSync(ctx, e.d); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for i := 0; i < 5; i++ {
		Kick(e.d)
		time.Sleep(600 * time.Millisecond)
	}
	if n := f.requests(); n != 1 {
		t.Fatalf("requests=%d, want exactly 1", n)
	}
	if st := Status(e.d); !strings.Contains(st.Error, "management key rejected") || st.Healthy {
		t.Fatalf("%+v", st)
	}
}

func TestSyncRetriesUntilSuccess(t *testing.T) {
	e := newEnv(t)
	f := newFakeMgmt(t, 500)
	e.useSidecar(f.URL)
	old := retryEvery
	retryEvery = 50 * time.Millisecond
	t.Cleanup(func() { retryEvery = old })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { RunSync(ctx, e.d); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, 2*time.Second, "retries", func() bool { return f.requests() >= 3 })
	f.mu.Lock()
	f.status = 0
	f.mu.Unlock()
	eventually(t, 2*time.Second, "sync after recovery", func() bool { return len(f.last()) == 2 })
	eventually(t, time.Second, "lastSync", func() bool { return !Status(e.d).LastSync.IsZero() })
}

func TestStatusNotConfigured(t *testing.T) {
	e := newEnv(t)
	if st := Status(e.d); st.Configured || st.Healthy {
		t.Fatalf("%+v", st)
	}
}

func TestRefreshAccountsCounts(t *testing.T) {
	e := newEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/credentials"):
			io.WriteString(w, `{"files":[{"name":"a.json","provider":"claude"},{"name":"b.json","provider":"codex"}]}`)
		case strings.HasSuffix(r.URL.Path, "/claude-api-key"):
			io.WriteString(w, `{"claude-api-key":[{"api-key":"k"}]}`)
		default: // real sidecar answers each list with null when empty
			io.WriteString(w, `{"codex-api-key":null,"gemini-api-key":null,"openai-compatibility":null}`)
		}
	}))
	t.Cleanup(srv.Close)
	e.useSidecar(srv.URL)
	refreshAccounts(context.Background(), e.d)
	if n := Status(e.d).AccountsCount; n != 3 {
		t.Fatalf("accounts %d, want 3", n)
	}
	srv.Close()
	refreshAccounts(context.Background(), e.d)
	if n := Status(e.d).AccountsCount; n != 3 {
		t.Fatalf("count must survive an unreachable sidecar, got %d", n)
	}
}
