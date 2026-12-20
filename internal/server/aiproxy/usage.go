package aiproxy

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/johannSo/ai-head/internal/server/cliproxy"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/server/store"
)

// Usage accounting.
//
// Token split: for Claude, tokens.input_tokens semantics follow
// token_breakdown (reference section 2.6), so cliproxy.PopUsage prefers
// token_breakdown.input.{uncached,cache_read,cache_write}_tokens whenever the
// record's breakdown quality is "complete" and falls back to the flat tokens
// object otherwise. usage.input_tokens is therefore always the non-cache
// input, which is what Cost expects. The queue has no ack, so a batch that
// fails to insert is kept in memory and retried on the next tick.

var usagePollEvery = 3 * time.Second

const usageBatch = 500

// RunUsage drains the sidecar's usage queue into the usage table every 3 s
// until ctx ends. It is a no-op without a sidecar.
func RunUsage(ctx context.Context, d *deps.Deps) {
	if d.AI == nil {
		return
	}
	t := time.NewTicker(usagePollEvery)
	defer t.Stop()
	loggedRejected := false
	for {
		// Once the management key is rejected PollUsage keeps returning
		// ErrUnauthorized without a request; that was logged the first time.
		if err := PollUsage(ctx, d); err != nil && ctx.Err() == nil && !(errors.Is(err, cliproxy.ErrUnauthorized) && loggedRejected) {
			loggedRejected = loggedRejected || errors.Is(err, cliproxy.ErrUnauthorized)
			log.Printf("aiproxy: usage poll: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// PollUsage pops usage records until a short batch comes back and stores them.
// After the management key was rejected it makes no request.
func PollUsage(ctx context.Context, d *deps.Deps) error {
	if d.AI == nil {
		return cliproxy.ErrNotConfigured
	}
	s := stateOf(d)
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	for {
		if len(s.pending) > 0 {
			if err := storeUsage(ctx, d, s.pending); err != nil {
				return err
			}
			s.pending = nil
		}
		s.mu.Lock()
		rejected := s.rejected
		s.mu.Unlock()
		if rejected {
			return cliproxy.ErrUnauthorized
		}
		recs, err := d.AI.PopUsage(ctx, usageBatch)
		if err != nil {
			if errors.Is(err, cliproxy.ErrUnauthorized) {
				s.mu.Lock()
				s.rejected, s.syncErr = true, MgmtRejected
				s.mu.Unlock()
			}
			return err
		}
		s.pending = recs
		if len(recs) < usageBatch {
			if len(recs) == 0 {
				return nil
			}
			err := storeUsage(ctx, d, recs)
			if err == nil {
				s.pending = nil
			}
			return err
		}
	}
}

// storeUsage inserts records in one transaction; execution_id dedupes.
func storeUsage(ctx context.Context, d *deps.Deps, recs []cliproxy.UsageRecord) error {
	tx, err := d.DB.SQL.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range recs {
		model := r.Alias
		if model == "" {
			model = r.Model
		}
		var keyID, deviceID sql.NullString
		if id, dev, err := LookupKey(ctx, d, r.APIKey); err == nil {
			keyID = sql.NullString{String: id, Valid: id != ""}
			deviceID = sql.NullString{String: dev, Valid: dev != ""}
		}
		status := "ok"
		if r.Failed {
			status = "error"
		}
		cost := Cost(lookupPrice(ctx, tx, r.Alias, r.Model), r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheCreationTokens)
		ts := r.Timestamp.UTC().UnixMilli()
		if r.Timestamp.IsZero() {
			ts = time.Now().UnixMilli()
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO usage(id, ts, key_id, device_id, provider, model, protocol, status, input_tokens, output_tokens,
			                   cache_read_tokens, cache_creation_tokens, cost, latency_ms, request_id, execution_id)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
			store.NewID(), ts, keyID, deviceID, r.Provider, model, r.Endpoint, status, r.InputTokens, r.OutputTokens,
			r.CacheReadTokens, r.CacheCreationTokens, cost, r.LatencyMS, nullStr(r.RequestID), nullStr(r.ExecutionID)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func nullStr(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// ---- GET /api/ai/usage ----

type usageRow struct {
	Key          string  `json:"key"`
	Requests     int     `json:"requests"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	Cost         float64 `json:"cost"`
	Errors       int     `json:"errors"`
	// Provider is set when every request in the row used the same provider.
	Provider            string `json:"provider"`
	CacheReadTokens     int64  `json:"cacheReadTokens"`
	CacheCreationTokens int64  `json:"cacheCreationTokens"`
}

func (a *api) usage(w http.ResponseWriter, r *http.Request) {
	days := 7
	if s := r.URL.Query().Get("days"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 3650 {
			httpx.Error(w, 400, "days must be 1..3650")
			return
		}
		days = n
	}
	var keyExpr, order string
	switch g := r.URL.Query().Get("groupBy"); g {
	case "", "day":
		keyExpr, order = `strftime('%Y-%m-%d', u.ts/1000, 'unixepoch')`, `1 ASC`
	case "model":
		keyExpr, order = `u.model`, `cost DESC, requests DESC, 1`
	case "device":
		keyExpr = `COALESCE(d.name, CASE WHEN COALESCE(u.device_id,'')='' THEN 'manual' ELSE 'deleted device' END)`
		order = `cost DESC, requests DESC, 1`
	default:
		httpx.Error(w, 400, "groupBy must be day, model or device")
		return
	}
	since := time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	rows, err := a.d.DB.SQL.QueryContext(r.Context(),
		`SELECT `+keyExpr+` AS k, COUNT(*) AS requests, COALESCE(SUM(u.input_tokens),0), COALESCE(SUM(u.output_tokens),0),
		        COALESCE(SUM(u.cost),0) AS cost, COALESCE(SUM(u.status='error'),0),
		        CASE WHEN COUNT(DISTINCT u.provider)=1 THEN MIN(u.provider) ELSE '' END,
		        COALESCE(SUM(u.cache_read_tokens),0), COALESCE(SUM(u.cache_creation_tokens),0)
		 FROM usage u LEFT JOIN devices d ON d.id=u.device_id
		 WHERE u.ts>=? GROUP BY k ORDER BY `+order, since)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []usageRow{}
	tot := usageRow{Key: "total"}
	for rows.Next() {
		var x usageRow
		if err := rows.Scan(&x.Key, &x.Requests, &x.InputTokens, &x.OutputTokens, &x.Cost, &x.Errors, &x.Provider, &x.CacheReadTokens, &x.CacheCreationTokens); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
		out = append(out, x)
		tot.Requests += x.Requests
		tot.InputTokens += x.InputTokens
		tot.OutputTokens += x.OutputTokens
		tot.Cost += x.Cost
		tot.Errors += x.Errors
		tot.CacheReadTokens += x.CacheReadTokens
		tot.CacheCreationTokens += x.CacheCreationTokens
	}
	httpx.JSON(w, 200, map[string]any{"rows": out, "totals": tot})
}
