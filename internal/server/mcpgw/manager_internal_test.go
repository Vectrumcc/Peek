package mcpgw

import (
	"context"
	"testing"
	"time"
)

// A Reload that lands between get's row read and its install must win: the
// stale upstream is discarded and the row is read again.
func TestGetDiscardsLoadRacingReload(t *testing.T) {
	d := testDeps(t)
	m := NewManager(d)
	t.Cleanup(m.Close)
	if _, err := d.DB.SQL.Exec(`INSERT INTO mcp_servers(id,name,mode,transport,command,created_at,updated_at)
VALUES('s1','s1','remote','stdio','/nonexistent/x',1,1)`); err != nil {
		t.Fatal(err)
	}
	fired := false
	testHookAfterLoad = func(id string) {
		if fired {
			return
		}
		fired = true
		// Concurrent PATCH: disable the server, then Reload.
		d.DB.SQL.Exec(`UPDATE mcp_servers SET enabled=0 WHERE id=?`, id)
		m.Reload(id)
	}
	t.Cleanup(func() { testHookAfterLoad = nil })
	if _, err := m.get(context.Background(), "s1"); err != ErrDisabled {
		t.Fatalf("get after racing reload: err = %v, want ErrDisabled", err)
	}
	if !fired {
		t.Fatal("hook not called")
	}
}

func TestBackoffSchedule(t *testing.T) {
	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second,
		5 * time.Minute, 5 * time.Minute}
	for i, w := range want {
		if got := backoff(HangBackoffMin, HangBackoffMax, i+1); got != w {
			t.Errorf("hang failure %d: %v, want %v", i+1, got, w)
		}
	}
	if got := backoff(HangBackoffMin, HangBackoffMax, 200); got != HangBackoffMax {
		t.Errorf("overflowing shift: %v", got)
	}
}
