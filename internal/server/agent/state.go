// Package agent implements the device-facing API: desired state, skill
// downloads, sync reports, SSE push and import.
package agent

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"

	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/server/aiproxy"
	"github.com/johannSo/ai-head/internal/server/assign"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/mcpgw"
	"github.com/johannSo/ai-head/internal/version"
)

// GatewayName is the name of the gateway entry written into harnesses.
const GatewayName = mcpgw.ReservedName

// BuildState computes the desired state of a device. publicURL is the hub's
// externally visible root URL (no trailing slash).
func BuildState(ctx context.Context, d *deps.Deps, publicURL, deviceID string) (protocol.DesiredState, error) {
	eff, err := assign.Effective(ctx, d.DB, deviceID)
	if err != nil {
		return protocol.DesiredState{}, err
	}
	st := protocol.DesiredState{
		LatestCLIVersion: version.Version,
		Harnesses:        map[protocol.Harness]protocol.HarnessState{},
	}
	for h, items := range eff {
		hs := protocol.HarnessState{Skills: []protocol.SkillRef{}, MCP: []protocol.MCPEntry{}}
		remote := false
		for _, it := range items {
			switch it.Kind {
			case assign.KindSkill:
				var name, cur string
				err := d.DB.SQL.QueryRowContext(ctx, `SELECT name, COALESCE(current_hash,'') FROM skills WHERE id=?`, it.ID).Scan(&name, &cur)
				if err == sql.ErrNoRows {
					continue
				} else if err != nil {
					return st, err
				}
				hash := cur
				if it.PinHash != "" {
					hash = it.PinHash
				}
				if hash == "" {
					continue
				}
				hs.Skills = append(hs.Skills, protocol.SkillRef{
					Name: name, Hash: hash, URL: publicURL + "/api/agent/skills/" + name + "/" + hash + ".tar.gz"})
			case assign.KindMCP:
				e, isRemote, err := loadMCP(ctx, d, it.ID)
				if err != nil {
					return st, err
				}
				if e == nil {
					continue
				}
				if isRemote {
					remote = true
				} else {
					hs.MCP = append(hs.MCP, *e)
				}
			case assign.KindAIProxy:
				key, err := aiproxy.DeviceKey(ctx, d, deviceID)
				if err != nil {
					return st, err
				}
				hs.AIProxy = &protocol.AIProxyConfig{BaseURL: publicURL, APIKey: key}
			}
		}
		if remote {
			tok, err := mcpgw.TokenFor(ctx, d, mcpgw.OwnerDevice, deviceID, h)
			if err != nil {
				return st, err
			}
			hs.MCP = append(hs.MCP, protocol.MCPEntry{
				Name: GatewayName, Type: "http", URL: publicURL + "/mcp",
				Headers: map[string]string{"Authorization": "Bearer " + tok}})
		}
		sort.Slice(hs.Skills, func(i, j int) bool { return hs.Skills[i].Name < hs.Skills[j].Name })
		sort.Slice(hs.MCP, func(i, j int) bool { return hs.MCP[i].Name < hs.MCP[j].Name })
		st.Harnesses[h] = hs
	}
	raw, err := json.Marshal(st.Harnesses)
	if err != nil {
		return st, err
	}
	sum := sha256.Sum256(raw)
	st.Revision = hex.EncodeToString(sum[:])
	return st, nil
}

// loadMCP returns the entry for a local-mode MCP, or (nil-entry marker) for a
// remote one. A missing row yields (nil, false, nil).
func loadMCP(ctx context.Context, d *deps.Deps, id string) (*protocol.MCPEntry, bool, error) {
	var name, mode, transport, command, args, envEnc, url, hdrEnc string
	err := d.DB.SQL.QueryRowContext(ctx,
		`SELECT name, mode, transport, command, args, env_enc, url, headers_enc FROM mcp_servers WHERE id=? AND enabled=1`, id).
		Scan(&name, &mode, &transport, &command, &args, &envEnc, &url, &hdrEnc)
	if err == sql.ErrNoRows {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	if mode != "local" {
		return &protocol.MCPEntry{Name: name}, true, nil
	}
	e := &protocol.MCPEntry{Name: name, Type: transport}
	if transport == "http" {
		e.URL = url
		if e.Headers, err = openMap(d, hdrEnc); err != nil {
			return nil, false, err
		}
	} else {
		e.Type = "stdio"
		e.Command = command
		json.Unmarshal([]byte(args), &e.Args)
		if e.Env, err = openMap(d, envEnc); err != nil {
			return nil, false, err
		}
	}
	return e, false, nil
}

func openMap(d *deps.Deps, enc string) (map[string]string, error) {
	if strings.TrimSpace(enc) == "" {
		return nil, nil
	}
	m := map[string]string{}
	if err := d.Box.OpenJSON(enc, &m); err != nil {
		return nil, err
	}
	if len(m) == 0 {
		return nil, nil
	}
	return m, nil
}
