// Package activity is the append-only activity log shown on the dashboard.
package activity

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/server/store"
)

// Kinds.
const (
	KindDevice  = "device"
	KindSync    = "sync"
	KindSkill   = "skill"
	KindMCP     = "mcp"
	KindMCPCall = "mcp-call"
	KindClient  = "client"
	KindAI      = "ai"
	KindAuth    = "auth"
)

const Retention = 30 * 24 * time.Hour

type Entry struct {
	ID      string          `json:"id"`
	TS      int64           `json:"ts"`
	Kind    string          `json:"kind"`
	Subject string          `json:"subject"`
	Message string          `json:"message"`
	Meta    json.RawMessage `json:"meta"`
}

type Log struct{ db *store.DB }

func New(db *store.DB) *Log { return &Log{db: db} }

// Add appends an entry; a failure is logged (never returned: logging must not
// break callers) and carries no entry content, so no secrets reach the log.
func (l *Log) Add(ctx context.Context, kind, subject, message string, meta any) {
	mj := []byte("{}")
	if meta != nil {
		if b, err := json.Marshal(meta); err == nil {
			mj = b
		}
	}
	if _, err := l.db.SQL.ExecContext(context.WithoutCancel(ctx),
		`INSERT INTO activity(id, ts, kind, subject, message, meta) VALUES(?,?,?,?,?,?)`,
		store.NewID(), time.Now().UnixMilli(), kind, subject, message, string(mj)); err != nil {
		log.Printf("activity: add %q entry: %v", kind, err)
	}
}

// Cursor is a paging position: entries strictly older than (TS, ID) in the
// list order (ts DESC, then insertion order DESC). An empty ID means ts < TS.
type Cursor struct {
	TS int64
	ID string
}

// ParseCursor reads "<ts>" (legacy) or "<ts>:<id>"; "" or garbage is no cursor.
func ParseCursor(s string) Cursor {
	tsPart, id, _ := strings.Cut(s, ":")
	ts, err := strconv.ParseInt(tsPart, 10, 64)
	if err != nil || ts <= 0 {
		return Cursor{}
	}
	return Cursor{TS: ts, ID: id}
}

func (c Cursor) String() string {
	if c.TS == 0 {
		return ""
	}
	return strconv.FormatInt(c.TS, 10) + ":" + c.ID
}

// List returns entries newest first, optionally filtered by kind and starting
// after the cursor. next is the cursor of the following page ("" when this
// page is the last).
func (l *Log) List(ctx context.Context, kind string, limit int, after Cursor) (items []Entry, next Cursor, err error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q := `SELECT id, ts, kind, subject, message, meta FROM activity WHERE 1=1`
	var args []any
	if kind != "" {
		q += ` AND kind=?`
		args = append(args, kind)
	}
	switch {
	case after.TS > 0 && after.ID != "":
		// Same-millisecond entries are ordered by rowid; a pruned cursor
		// row degrades to ts < TS.
		q += ` AND (ts<? OR (ts=? AND rowid<(SELECT rowid FROM activity WHERE id=?)))`
		args = append(args, after.TS, after.TS, after.ID)
	case after.TS > 0:
		q += ` AND ts<?`
		args = append(args, after.TS)
	}
	q += ` ORDER BY ts DESC, rowid DESC LIMIT ?`
	args = append(args, limit)
	rows, err := l.db.SQL.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, Cursor{}, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var meta string
		if err := rows.Scan(&e.ID, &e.TS, &e.Kind, &e.Subject, &e.Message, &meta); err != nil {
			return nil, Cursor{}, err
		}
		e.Meta = json.RawMessage(meta)
		out = append(out, e)
	}
	if len(out) == limit {
		last := out[len(out)-1]
		next = Cursor{TS: last.TS, ID: last.ID}
	}
	return out, next, rows.Err()
}

// Prune deletes entries older than Retention.
func (l *Log) Prune(ctx context.Context) error {
	_, err := l.db.SQL.ExecContext(ctx, `DELETE FROM activity WHERE ts < ?`,
		time.Now().Add(-Retention).UnixMilli())
	return err
}

// RunPruner prunes immediately and then hourly until ctx is cancelled.
func (l *Log) RunPruner(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		l.Prune(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// MountSession (takes the Log, not deps, to avoid an import cycle) registers
// GET /api/activity (behind RequireSession). Query: kind, limit, before (a
// nextBefore value, or a bare ts). Response: {items, nextBefore} where
// nextBefore is "" on the last page.
func MountSession(r chi.Router, l *Log) {
	r.Get("/api/activity", func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		es, next, err := l.List(req.Context(), q.Get("kind"), limit, ParseCursor(q.Get("before")))
		if err != nil {
			httpx.Error(w, 500, "internal error")
			return
		}
		httpx.JSON(w, 200, map[string]any{"items": es, "nextBefore": next.String()})
	})
}
