package assign

import (
	"context"
	"sort"

	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/server/store"
)

// Cell is one harness column of a matrix row.
type Cell struct {
	Effective bool   `json:"effective"`
	Source    string `json:"source"` // profile|device|none
	Effect    string `json:"effect"` // device: include|exclude|inherit; profile: include|inherit
	PinHash   string `json:"pinHash,omitempty"`
}

type Row struct {
	ItemKind string                    `json:"itemKind"`
	ItemID   string                    `json:"itemId"`
	Name     string                    `json:"name"`
	Cells    map[protocol.Harness]Cell `json:"cells"`
}

type MatrixResponse struct {
	Harnesses []protocol.Harness `json:"harnesses"`
	Rows      []Row              `json:"rows"`
}

type namedItem struct {
	key     itemKey
	name    string
	enabled bool
}

func listItems(ctx context.Context, db *store.DB) ([]namedItem, error) {
	var out []namedItem
	for _, q := range []struct{ kind, sql string }{
		{KindSkill, `SELECT id, name, 1 FROM skills ORDER BY name, id`},
		{KindMCP, `SELECT id, name, enabled FROM mcp_servers ORDER BY name, id`},
	} {
		rows, err := db.SQL.QueryContext(ctx, q.sql)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var n namedItem
			var en int
			if err := rows.Scan(&n.key.id, &n.name, &en); err != nil {
				rows.Close()
				return nil, err
			}
			n.key.kind = q.kind
			n.enabled = en != 0
			out = append(out, n)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	out = append(out, namedItem{key: itemKey{KindAIProxy, ""}, name: "AI proxy", enabled: true})
	return out, nil
}

// Matrix builds the assignment matrix for a device or profile scope: one row
// per skill, MCP server and one aiproxy row.
func Matrix(ctx context.Context, db *store.DB, scopeKind, scopeID string) (*MatrixResponse, error) {
	items, err := listItems(ctx, db)
	if err != nil {
		return nil, err
	}
	resp := &MatrixResponse{Rows: []Row{}}
	var own, prof scopeRows
	switch scopeKind {
	case ScopeDevice:
		di, err := loadDevice(ctx, db, scopeID)
		if err != nil {
			return nil, err
		}
		resp.Harnesses = di.harnesses
		if own, err = loadScope(ctx, db, ScopeDevice, scopeID); err != nil {
			return nil, err
		}
		if di.profileID != "" {
			if prof, err = loadScope(ctx, db, ScopeProfile, di.profileID); err != nil {
				return nil, err
			}
		}
	case ScopeProfile:
		var n int
		db.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM profiles WHERE id=?`, scopeID).Scan(&n)
		if n == 0 {
			return nil, ErrNotFound
		}
		resp.Harnesses = append([]protocol.Harness(nil), protocol.AllHarnesses...)
		if own, err = loadScope(ctx, db, ScopeProfile, scopeID); err != nil {
			return nil, err
		}
	default:
		return nil, ErrNotFound
	}
	if resp.Harnesses == nil {
		resp.Harnesses = []protocol.Harness{}
	}
	for _, it := range items {
		row := Row{ItemKind: it.key.kind, ItemID: it.key.id, Name: it.name, Cells: map[protocol.Harness]Cell{}}
		for _, h := range resp.Harnesses {
			c := Cell{Source: "none", Effect: EffectInherit}
			a, hasOwn := own[h][it.key]
			if scopeKind == ScopeProfile {
				if hasOwn && a.effect == EffectInclude {
					c.Effect, c.Effective, c.Source = EffectInclude, true, ScopeProfile
				}
			} else {
				pa, hasProf := prof[h][it.key]
				profInc := hasProf && pa.effect == EffectInclude
				if hasOwn {
					c.Effect = a.effect
				}
				switch {
				case hasOwn && a.effect == EffectInclude:
					c.Effective, c.Source = true, ScopeDevice
					if it.key.kind == KindSkill {
						c.PinHash = a.pin
					}
				case hasOwn && a.effect == EffectExclude:
					c.Source = ScopeDevice
				case profInc:
					c.Effective, c.Source = true, ScopeProfile
				}
			}
			if !it.enabled {
				c.Effective = false
			}
			row.Cells[h] = c
		}
		resp.Rows = append(resp.Rows, row)
	}
	sort.SliceStable(resp.Rows, func(i, j int) bool { return kindOrder(resp.Rows[i].ItemKind) < kindOrder(resp.Rows[j].ItemKind) })
	return resp, nil
}

func kindOrder(k string) int {
	switch k {
	case KindSkill:
		return 0
	case KindMCP:
		return 1
	}
	return 2
}
