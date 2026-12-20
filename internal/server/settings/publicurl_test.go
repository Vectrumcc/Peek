package settings

import (
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/johannSo/ai-head/internal/server/store"
)

func TestResolvePublicURLScheme(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.SQL.Close()
	s := New(db)
	r := httptest.NewRequest("GET", "http://hub.example/x", nil)
	r.Header.Set("X-Forwarded-Proto", "https") // the caller, not the header, decides
	if got := s.ResolvePublicURL("", r, false); got != "http://hub.example" {
		t.Fatalf("untrusted forwarded proto leaked into scheme: %q", got)
	}
	if got := s.ResolvePublicURL("", r, true); got != "https://hub.example" {
		t.Fatalf("https request: %q", got)
	}
	if got := s.ResolvePublicURL("https://env.example/", r, false); got != "https://env.example" {
		t.Fatalf("env url: %q", got)
	}
}
