// Package activity is the append-only activity log shown on the dashboard.
package activity

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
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

// Add appends an entry; failures are swallowed (logging must not break callers).
func (l *Log) Add(ctx context.Context, kind, subject, message string, meta any) {
	mj := []byte("{}")
	if meta != nil {
		if b, err := json.Marshal(meta); err == nil {
			mj = b
		}
	}
	l.db.SQL.ExecContext(context.WithoutCancel(ctx),
		`INSERT INTO activity(id, ts, kind, subject, message, meta) VALUES(?,?,?,?,?,?)`,
		store.NewID(), time.Now().UnixMilli(), kind, subject, message, string(mj))
}

// List returns entries newest first, optionally filtered by kind and limited
// to ts < before (when before > 0).
func (l *Log) List(ctx context.Context, kind string, limit int, before int64) ([]Entry, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q := `SELECT id, ts, kind, subject, message, meta FROM activity WHERE 1=1`
	var args []any
	if kind != "" {
		q += ` AND kind=?`
		args = append(args, kind)
	}
	if before > 0 {
		q += ` AND ts<?`
		args = append(args, before)
	}
	q += ` ORDER BY ts DESC, rowid DESC LIMIT ?`
	args = append(args, limit)
	rows, err := l.db.SQL.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var meta string
		if err := rows.Scan(&e.ID, &e.TS, &e.Kind, &e.Subject, &e.Message, &meta); err != nil {
			return nil, err
		}
		e.Meta = json.RawMessage(meta)
		out = append(out, e)
	}
	return out, rows.Err()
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

// MountSession (takes the Log, not deps, to avoid an import cycle) registers GET /api/activity (behind RequireSession).
func MountSession(r chi.Router, l *Log) {
	r.Get("/api/activity", func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
		es, err := l.List(req.Context(), q.Get("kind"), limit, before)
		if err != nil {
			httpx.Error(w, 500, "internal error")
			return
		}
		httpx.JSON(w, 200, es)
	})
}
