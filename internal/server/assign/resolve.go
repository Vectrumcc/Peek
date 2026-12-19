// Package assign implements profiles, include/exclude assignments and the
// resolution of a device's effective item set per harness.
package assign

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"

	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/store"
)

// Item kinds.
const (
	KindSkill   = "skill"
	KindMCP     = "mcp"
	KindAIProxy = "aiproxy"
)

// Scope kinds.
const (
	ScopeDevice  = "device"
	ScopeProfile = "profile"
)

// Effects.
const (
	EffectInclude = "include"
	EffectExclude = "exclude"
	EffectInherit = "inherit"
)

// ErrNotFound is returned when a device or profile does not exist.
var ErrNotFound = errors.New("not found")

// Item is one resolved item. The aiproxy item has an empty ID.
type Item struct {
	Kind    string
	ID      string
	PinHash string
}

type itemKey struct{ kind, id string }

type assignment struct {
	effect string
	pin    string
}

// scopeRows maps harness -> item -> assignment for one scope.
type scopeRows map[protocol.Harness]map[itemKey]assignment

func loadScope(ctx context.Context, db *store.DB, scopeKind, scopeID string) (scopeRows, error) {
	rows, err := db.SQL.QueryContext(ctx,
		`SELECT harness, item_kind, item_id, effect, COALESCE(pin_hash,'') FROM assignments WHERE scope_kind=? AND scope_id=?`,
		scopeKind, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := scopeRows{}
	for rows.Next() {
		var h, kind, id string
		var a assignment
		if err := rows.Scan(&h, &kind, &id, &a.effect, &a.pin); err != nil {
			return nil, err
		}
		hh := protocol.Harness(h)
		if out[hh] == nil {
			out[hh] = map[itemKey]assignment{}
		}
		out[hh][itemKey{kind, id}] = a
	}
	return out, rows.Err()
}

type deviceInfo struct {
	profileID string
	harnesses []protocol.Harness
}

func loadDevice(ctx context.Context, db *store.DB, id string) (*deviceInfo, error) {
	var prof sql.NullString
	var hs string
	err := db.SQL.QueryRowContext(ctx, `SELECT profile_id, harnesses FROM devices WHERE id=? AND revoked=0`, id).Scan(&prof, &hs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	di := &deviceInfo{profileID: prof.String}
	var raw []string
	json.Unmarshal([]byte(hs), &raw)
	for _, h := range protocol.AllHarnesses { // canonical order, known IDs only
		for _, r := range raw {
			if string(h) == r {
				di.harnesses = append(di.harnesses, h)
				break
			}
		}
	}
	return di, nil
}

// available returns the set of items that currently exist and are usable
// (skills present, MCP servers present and enabled).
func available(ctx context.Context, db *store.DB) (map[itemKey]bool, error) {
	out := map[itemKey]bool{{KindAIProxy, ""}: true}
	for _, q := range []struct{ kind, sql string }{
		{KindSkill, `SELECT id FROM skills`},
		{KindMCP, `SELECT id FROM mcp_servers WHERE enabled=1`},
	} {
		rows, err := db.SQL.QueryContext(ctx, q.sql)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[itemKey{q.kind, id}] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// resolve computes the effective items per detected harness. When avail is
// nil, existence/enabled filtering is skipped.
func resolve(ctx context.Context, db *store.DB, deviceID string, avail map[itemKey]bool) (map[protocol.Harness][]Item, error) {
	di, err := loadDevice(ctx, db, deviceID)
	if err != nil {
		return nil, err
	}
	var prof scopeRows
	if di.profileID != "" {
		if prof, err = loadScope(ctx, db, ScopeProfile, di.profileID); err != nil {
			return nil, err
		}
	}
	dev, err := loadScope(ctx, db, ScopeDevice, deviceID)
	if err != nil {
		return nil, err
	}
	out := map[protocol.Harness][]Item{}
	for _, h := range di.harnesses {
		set := map[itemKey]string{}
		for k, a := range prof[h] {
			if a.effect == EffectInclude {
				set[k] = ""
			}
		}
		for k, a := range dev[h] {
			switch a.effect {
			case EffectInclude:
				set[k] = a.pin
			case EffectExclude:
				delete(set, k)
			}
		}
		items := []Item{}
		for k, pin := range set {
			if avail != nil && !avail[k] {
				continue
			}
			items = append(items, Item{Kind: k.kind, ID: k.id, PinHash: pin})
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].Kind != items[j].Kind {
				return items[i].Kind < items[j].Kind
			}
			return items[i].ID < items[j].ID
		})
		out[h] = items
	}
	return out, nil
}

// Effective returns, for each harness detected on the device, the items it
// should have: profile includes + device includes - device excludes. A device
// include's pin hash is kept. Deleted items and disabled MCPs are dropped.
func Effective(ctx context.Context, db *store.DB, deviceID string) (map[protocol.Harness][]Item, error) {
	av, err := available(ctx, db)
	if err != nil {
		return nil, err
	}
	return resolve(ctx, db, deviceID, av)
}

// DevicesWithItem returns the devices whose effective set contains the item
// for any harness. Existence/enabled filtering is deliberately skipped so a
// deleted or just-disabled item still reports the devices that had it (call
// NotifyItem after such a change).
func DevicesWithItem(ctx context.Context, db *store.DB, kind, id string) ([]string, error) {
	rows, err := db.SQL.QueryContext(ctx, `
SELECT DISTINCT d.id FROM devices d
JOIN assignments a ON a.effect='include' AND a.item_kind=? AND a.item_id=?
 AND ((a.scope_kind='device' AND a.scope_id=d.id) OR (a.scope_kind='profile' AND a.scope_id=d.profile_id))
WHERE d.revoked=0 ORDER BY d.id`, kind, id)
	if err != nil {
		return nil, err
	}
	var cands []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			rows.Close()
			return nil, err
		}
		cands = append(cands, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []string{}
	for _, dev := range cands {
		eff, err := resolve(ctx, db, dev, nil)
		if err != nil {
			return nil, err
		}
	found:
		for _, items := range eff {
			for _, it := range items {
				if it.Kind == kind && it.ID == id {
					out = append(out, dev)
					break found
				}
			}
		}
	}
	return out, nil
}

// NotifyItem notifies every device whose effective set contains the item.
func NotifyItem(ctx context.Context, d *deps.Deps, kind, id string) {
	devs, err := DevicesWithItem(ctx, d.DB, kind, id)
	if err != nil {
		return
	}
	for _, dev := range devs {
		d.Events.Notify(dev)
	}
}
