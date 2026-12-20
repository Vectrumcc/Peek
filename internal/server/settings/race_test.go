package settings

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/johannSo/ai-head/internal/server/store"
)

// A Set that lands between Get's DB read and its cache fill must not leave the
// pre-Set value cached.
func TestGetSetRaceDoesNotCacheStaleValue(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.SQL.Close()
	s := New(db)
	if err := s.Set("k", "old"); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	s.afterRead = func() {
		s.afterRead = nil
		go func() { defer close(done); s.Set("k", "new") }()
		// Give a (wrongly) unlocked Set the chance to finish inside the window.
		select {
		case <-done:
		case <-time.After(100 * time.Millisecond):
		}
	}
	if got := s.Get("k"); got != "old" {
		t.Fatalf("first Get = %q, want the value read before the Set", got)
	}
	<-done
	if got := s.Get("k"); got != "new" {
		t.Fatalf("Get after Set = %q, stale value was cached", got)
	}
}
