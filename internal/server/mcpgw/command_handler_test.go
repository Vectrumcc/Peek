package mcpgw_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

type parsedResp struct {
	Draft struct {
		Name, Transport, URL, Auth string
	} `json:"draft"`
	Notes []string `json:"notes"`
}

func TestParseCommandEndpointProbesAuth(t *testing.T) {
	e := newEnv(t)
	locked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="x"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer locked.Close()
	open := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer open.Close()

	var got parsedResp
	e.json("POST", "/api/mcp/parse-command", jsonStr(map[string]string{"command": "claude mcp add --transport http sentry " + locked.URL + "/mcp"}), 200, &got)
	if got.Draft.Name != "sentry" || got.Draft.Transport != "http" || got.Draft.Auth != "oauth" || len(got.Notes) != 1 {
		t.Fatalf("locked server: %+v", got)
	}

	got = parsedResp{}
	e.json("POST", "/api/mcp/parse-command", jsonStr(map[string]string{"command": "claude mcp add --transport http free " + open.URL + "/mcp"}), 200, &got)
	if got.Draft.Auth != "none" || len(got.Notes) != 0 {
		t.Fatalf("open server: %+v", got)
	}

	closedURL := open.URL
	open.Close()
	got = parsedResp{}
	e.json("POST", "/api/mcp/parse-command", jsonStr(map[string]string{"command": closedURL + "/mcp"}), 200, &got)
	if got.Draft.Auth != "none" || len(got.Notes) != 1 {
		t.Fatalf("unreachable server: %+v", got)
	}

	e.json("POST", "/api/mcp/parse-command", jsonStr(map[string]string{"command": "claude mcp list"}), 400, nil)
}
