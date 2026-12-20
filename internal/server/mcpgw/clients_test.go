package mcpgw_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/johannSo/ai-head/internal/server/mcpgw"
)

func TestClientsCRUD(t *testing.T) {
	e := newEnv(t)
	fake := e.addServer("fake", "stdio", stdioFake, nil, nil, "", nil)
	web := e.addServer("web", "http", "", nil, nil, "http://127.0.0.1:1/mcp", nil)

	e.json("POST", "/api/clients", `{"name":"  "}`, 400, nil)
	e.json("POST", "/api/clients", jsonStr(map[string]any{"name": "x", "servers": []access{{MCPID: "nope"}}}), 400, nil)
	e.json("POST", "/api/clients", jsonStr(map[string]any{"name": "x", "servers": []access{{MCPID: fake}, {MCPID: fake}}}), 400, nil)

	c := e.newClient(" CI Bot ", access{MCPID: fake, DisabledTools: []string{"grow", " add ", "add", ""}})
	if c.Name != "CI Bot" || c.ID == "" || c.CreatedAt == 0 || c.LastUsedAt != nil || c.URL != e.ts.URL+"/mcp" {
		t.Fatalf("created = %+v", c)
	}
	if len(c.Servers) != 1 || c.Servers[0].MCPID != fake || c.Servers[0].Name != "fake" ||
		strings.Join(c.Servers[0].DisabledTools, ",") != "add,grow" {
		t.Fatalf("servers = %+v", c.Servers)
	}

	var list []clientJSON
	e.json("GET", "/api/clients", "", 200, &list)
	if len(list) != 1 || list[0].Token != "" || list[0].ID != c.ID {
		t.Fatalf("list = %+v", list)
	}
	var mcp mcpJSON
	e.json("GET", "/api/mcp/"+fake, "", 200, &mcp)
	if mcp.UsedBy.Clients != 1 {
		t.Fatalf("usedBy = %+v", mcp.UsedBy)
	}

	var got clientJSON
	e.json("PATCH", "/api/clients/"+c.ID, `{"name":"Renamed"}`, 200, &got)
	if got.Name != "Renamed" {
		t.Fatalf("patched = %+v", got)
	}
	e.json("PUT", "/api/clients/"+c.ID+"/access", jsonStr(map[string]any{"servers": []access{{MCPID: web}}}), 200, &got)
	if len(got.Servers) != 1 || got.Servers[0].MCPID != web || got.Servers[0].DisabledTools == nil {
		t.Fatalf("access = %+v", got.Servers)
	}
	e.json("PUT", "/api/clients/nope/access", `{"servers":[]}`, 404, nil)
	e.json("PATCH", "/api/clients/nope", `{"name":"x"}`, 404, nil)
	e.json("POST", "/api/clients/nope/rotate", "", 404, nil)

	// A client may also hold an aih_mcp_ token; delete removes it.
	if _, err := mcpgw.TokenFor(t.Context(), e.s.Deps, mcpgw.OwnerClient, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	e.json("DELETE", "/api/clients/"+c.ID, "", 204, nil)
	e.json("GET", "/api/clients/"+c.ID, "", 404, nil)
	var n int
	e.s.DB.SQL.QueryRow(`SELECT (SELECT COUNT(*) FROM client_mcp) + (SELECT COUNT(*) FROM mcp_tokens)`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d leftover client_mcp/mcp_tokens rows", n)
	}
	if resp := rawStatus(t, e, c.Token); resp.StatusCode != 401 {
		t.Fatalf("deleted client token: %d", resp.StatusCode)
	}

	var page struct {
		Items []struct {
			Message string `json:"message"`
		} `json:"items"`
	}
	e.json("GET", "/api/activity?kind=client", "", 200, &page)
	acts := page.Items
	if len(acts) != 4 {
		t.Fatalf("client activity = %+v", acts)
	}
}

func TestClientSnippets(t *testing.T) {
	e := newEnv(t)
	c := e.newClient("My Laptop")
	var res struct {
		URL      string            `json:"url"`
		Snippets map[string]string `json:"snippets"`
	}
	e.json("GET", "/api/clients/"+c.ID+"/snippets", "", 200, &res)
	url := e.ts.URL + "/mcp"
	if res.URL != url {
		t.Fatalf("url = %q", res.URL)
	}
	s := res.Snippets
	want := `claude mcp add --scope user --transport http aihead-my-laptop ` + url + ` --header "Authorization: Bearer <TOKEN>"`
	if s["claude-code"] != want {
		t.Fatalf("claude-code = %q", s["claude-code"])
	}

	wantCodex := "[mcp_servers.aihead-my-laptop]\nurl = \"" + url + "\"\nhttp_headers = { Authorization = \"Bearer <TOKEN>\" }\n"
	if s["codex"] != wantCodex {
		t.Fatalf("codex = %q", s["codex"])
	}

	var oc struct {
		MCP struct {
			Servers map[string]struct {
				Type    string            `json:"type"`
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
				OAuth   *bool             `json:"oauth"`
			} `json:"servers"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(s["opencode"]), &oc); err != nil {
		t.Fatalf("opencode: %v", err)
	}
	o := oc.MCP.Servers["aihead-my-laptop"]
	if o.Type != "remote" || o.URL != url || o.Headers["Authorization"] != "Bearer <TOKEN>" || o.OAuth == nil || *o.OAuth ||
		!strings.Contains(s["opencode"], "\n  ") || strings.Contains(s["opencode"], "\\u003c") {
		t.Fatalf("opencode = %s", s["opencode"])
	}
	if !strings.Contains(s["generic"], url) || !strings.Contains(s["generic"], "Authorization: Bearer <TOKEN>") {
		t.Fatalf("generic = %q", s["generic"])
	}

	// A token in the query is ignored: tokens never travel in URLs (the web
	// substitutes <TOKEN> client-side).
	e.json("GET", "/api/clients/"+c.ID+"/snippets?token="+c.Token, "", 200, &res)
	for k, v := range res.Snippets {
		if strings.Contains(v, c.Token) || !strings.Contains(v, "<TOKEN>") {
			t.Fatalf("%s with token query = %q", k, v)
		}
	}
	e.json("GET", "/api/clients/nope/snippets", "", 404, nil)

	if got := mcpgw.SnippetEntryName("!!!"); got != "aihead-client" {
		t.Fatalf("entry name = %q", got)
	}
}
