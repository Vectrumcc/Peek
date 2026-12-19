package mcpgw

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/events"
	"github.com/johannSo/ai-head/internal/server/store"
)

func testDeps(t *testing.T) *deps.Deps {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.SQL.Close() })
	return &deps.Deps{DB: db, Box: crypto.Box{Key: make([]byte, 32)}, Events: events.New(),
		Activity: activity.New(db), PublicURL: func(*http.Request) string { return "http://x" }}
}

func TestTokenForStableLookupRotate(t *testing.T) {
	d := testDeps(t)
	ctx := context.Background()
	a, err := TokenFor(ctx, d, OwnerDevice, "dev1", protocol.ClaudeCode)
	if err != nil || !strings.HasPrefix(a, "aih_mcp_") {
		t.Fatalf("tok=%q err=%v", a, err)
	}
	if b, _ := TokenFor(ctx, d, OwnerDevice, "dev1", protocol.ClaudeCode); b != a {
		t.Fatal("not stable")
	}
	if c, _ := TokenFor(ctx, d, OwnerDevice, "dev1", protocol.Codex); c == a {
		t.Fatal("harnesses must differ")
	}
	k, id, h, err := LookupToken(ctx, d, a)
	if err != nil || k != OwnerDevice || id != "dev1" || h != protocol.ClaudeCode {
		t.Fatalf("lookup %v %v %v %v", k, id, h, err)
	}
	if _, _, _, err := LookupToken(ctx, d, "aih_mcp_nope"); err != ErrBadToken {
		t.Fatalf("err=%v", err)
	}
	n, _ := RotateToken(ctx, d, OwnerDevice, "dev1", protocol.ClaudeCode)
	if n == a {
		t.Fatal("rotate kept token")
	}
	if _, _, _, err := LookupToken(ctx, d, a); err != ErrBadToken {
		t.Fatal("old token still valid")
	}
	// clients use harness ""
	if tok, err := TokenFor(ctx, d, OwnerClient, "c1", ""); err != nil || tok == "" {
		t.Fatal(err)
	}
}
