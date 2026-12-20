package activity

import (
	"context"
	"testing"

	"github.com/johannSo/ai-head/internal/server/store"
)

func TestListPagesThroughSameMillisecond(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/a.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.SQL.Close()
	// Five entries, three of them in the same millisecond straddling a page boundary.
	for i, ts := range []int64{1000, 2000, 2000, 2000, 3000} {
		if _, err := db.SQL.Exec(`INSERT INTO activity(id,ts,kind,subject,message,meta) VALUES(?,?,?,?,?,'{}')`,
			store.NewID(), ts, "sync", "s", string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	l := New(db)
	ctx := context.Background()
	var got string
	cur := Cursor{}
	for page := 0; page < 5; page++ {
		items, next, err := l.List(ctx, "", 2, cur)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range items {
			got += e.Message
		}
		if next.String() == "" {
			break
		}
		cur = ParseCursor(next.String())
	}
	if got != "edcba" {
		t.Fatalf("paged = %q", got)
	}
	// Legacy bare-ts cursor still works.
	items, _, _ := l.List(ctx, "", 10, ParseCursor("2000"))
	if len(items) != 1 || items[0].Message != "a" {
		t.Fatalf("legacy = %+v", items)
	}
	if c := ParseCursor("x:y"); c.TS != 0 {
		t.Fatalf("garbage cursor = %+v", c)
	}
}
