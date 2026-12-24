package assign

import (
	"context"
	"errors"
	"slices"
	"sort"

	"github.com/johannSo/Peek/internal/protocol"
	"github.com/johannSo/Peek/internal/server/store"
)

// Cell is one harness column of a matrix row.
type Cell struct {
	Effective bool   `json:"effective"`
	Source    string `json:"source"` // profile|device|none
	Effect    string `json:"effect"` // device: include|exclude|inherit; profile: include|inherit
	PinHash   string `json:"pinHash,omitempty"`
	// Inherited: the device's profile includes the item (device scope only),
	// so this is what effect "inherit" resolves to.
	Inherited bool `json:"inherited,omitempty"`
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
			row.Cells[h] = cellFor(scopeKind, own, prof, h, it)
		}
		resp.Rows = append(resp.Rows, row)
	}
	sort.SliceStable(resp.Rows, func(i, j int) bool { return kindOrder(resp.Rows[i].ItemKind) < kindOrder(resp.Rows[j].ItemKind) })
	return resp, nil
}

// cellFor resolves one item for one harness of a scope. prof is the device's
// profile (nil for none, and for profile scope).
func cellFor(scopeKind string, own, prof scopeRows, h protocol.Harness, it namedItem) Cell {
	c := Cell{Source: "none", Effect: EffectInherit}
	a, hasOwn := own[h][it.key]
	if scopeKind == ScopeProfile {
		if hasOwn && a.effect == EffectInclude {
			c.Effect, c.Effective, c.Source = EffectInclude, true, ScopeProfile
		}
	} else {
		c.Inherited = prof[h][it.key].effect == EffectInclude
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
		case c.Inherited:
			c.Effective, c.Source = true, ScopeProfile
		}
	}
	if !it.enabled {
		c.Effective = false
	}
	return c
}

// Target is a device or profile an item can be assigned to.
type Target struct {
	Scope string `json:"scope"` // device|profile
	ID    string `json:"id"`
	Name  string `json:"name"`
	// Profile is the name of the device's profile, "" for none.
	Profile string                    `json:"profile"`
	Cells   map[protocol.Harness]Cell `json:"cells"`
}

// Targets is the matrix seen from one item: every profile, then every
// device, with the item's state per harness. It returns ErrNotFound for an
// unknown item.
func Targets(ctx context.Context, db *store.DB, kind, id string) ([]Target, error) {
	items, err := listItems(ctx, db)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(items, func(it namedItem) bool { return it.key == itemKey{kind, id} })
	if i < 0 {
		return nil, ErrNotFound
	}
	item := items[i]

	type named struct{ id, name string }
	list := func(q string) (out []named, err error) {
		rows, err := db.SQL.QueryContext(ctx, q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var n named
			if err := rows.Scan(&n.id, &n.name); err != nil {
				return nil, err
			}
			out = append(out, n)
		}
		return out, rows.Err()
	}
	profiles, err := list(`SELECT id, name FROM profiles ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	devices, err := list(`SELECT id, name FROM devices WHERE revoked=0 ORDER BY name, id`)
	if err != nil {
		return nil, err
	}

	out := []Target{}
	profRows, profNames := map[string]scopeRows{}, map[string]string{}
	for _, p := range profiles {
		rows, err := loadScope(ctx, db, ScopeProfile, p.id)
		if err != nil {
			return nil, err
		}
		profRows[p.id], profNames[p.id] = rows, p.name
		t := Target{Scope: ScopeProfile, ID: p.id, Name: p.name, Cells: map[protocol.Harness]Cell{}}
		for _, h := range protocol.AllHarnesses {
			t.Cells[h] = cellFor(ScopeProfile, rows, nil, h, item)
		}
		out = append(out, t)
	}
	for _, d := range devices {
		di, err := loadDevice(ctx, db, d.id)
		if errors.Is(err, ErrNotFound) { // revoked meanwhile
			continue
		}
		if err != nil {
			return nil, err
		}
		own, err := loadScope(ctx, db, ScopeDevice, d.id)
		if err != nil {
			return nil, err
		}
		t := Target{Scope: ScopeDevice, ID: d.id, Name: d.name, Profile: profNames[di.profileID], Cells: map[protocol.Harness]Cell{}}
		for _, h := range di.harnesses {
			t.Cells[h] = cellFor(ScopeDevice, own, profRows[di.profileID], h, item)
		}
		out = append(out, t)
	}
	return out, nil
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
