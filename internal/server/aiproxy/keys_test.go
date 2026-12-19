package aiproxy

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/events"
	"github.com/johannSo/ai-head/internal/server/store"
)

func TestDeviceKeyStableAndLookup(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.SQL.Close()
	d := &deps.Deps{DB: db, Box: crypto.Box{Key: make([]byte, 32)}, Events: events.New(),
		Activity: activity.New(db), PublicURL: func(*http.Request) string { return "" }}
	ctx := context.Background()
	db.SQL.Exec(`INSERT INTO devices(id,name,token_hash,created_at) VALUES('d1','laptop','h',1)`)
	k, err := DeviceKey(ctx, d, "d1")
	if err != nil || !strings.HasPrefix(k, "aih_key_") {
		t.Fatalf("key=%q err=%v", k, err)
	}
	if k2, _ := DeviceKey(ctx, d, "d1"); k2 != k {
		t.Fatal("not stable")
	}
	var name string
	db.SQL.QueryRow(`SELECT name FROM ai_keys WHERE device_id='d1'`).Scan(&name)
	if name != "device:laptop" {
		t.Fatalf("name=%q", name)
	}
	_, dev, err := LookupKey(ctx, d, k)
	if err != nil || dev != "d1" {
		t.Fatalf("dev=%q err=%v", dev, err)
	}
	if _, _, err := LookupKey(ctx, d, "aih_key_x"); err != ErrBadKey {
		t.Fatal(err)
	}
}
