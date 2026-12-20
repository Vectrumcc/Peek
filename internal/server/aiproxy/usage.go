package aiproxy

import (
	"net/http"
	"strconv"
	"time"

	"github.com/johannSo/ai-head/internal/server/httpx"
)

// ---- GET /api/ai/usage ----

type usageRow struct {
	Key          string  `json:"key"`
	Requests     int     `json:"requests"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	Cost         float64 `json:"cost"`
	Errors       int     `json:"errors"`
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
		        COALESCE(SUM(u.cost),0) AS cost, COALESCE(SUM(u.status='error'),0)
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
		if err := rows.Scan(&x.Key, &x.Requests, &x.InputTokens, &x.OutputTokens, &x.Cost, &x.Errors); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
		out = append(out, x)
		tot.Requests += x.Requests
		tot.InputTokens += x.InputTokens
		tot.OutputTokens += x.OutputTokens
		tot.Cost += x.Cost
		tot.Errors += x.Errors
	}
	httpx.JSON(w, 200, map[string]any{"rows": out, "totals": tot})
}
