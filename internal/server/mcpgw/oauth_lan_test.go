package mcpgw_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// lanStart starts a sign-in as a browser on a LAN address over plain http
// (Host 192.168.2.114:8090) would.
func (e *env) lanStart(id string) startResp {
	e.t.Helper()
	req, _ := http.NewRequest("POST", e.ts.URL+"/api/mcp/servers/"+id+"/oauth/start", nil)
	req.Host = "192.168.2.114:8090"
	req.AddCookie(e.cookie)
	req.Header.Set("X-Requested-With", "aihead")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		e.t.Fatalf("start = %d %s", resp.StatusCode, b)
	}
	var st startResp
	if err := json.Unmarshal(b, &st); err != nil {
		e.t.Fatal(err)
	}
	return st
}

const lanRedirect = "http://127.0.0.1:8090/api/mcp/oauth/callback"

func TestOAuthLANHubUsesLoopbackRedirect(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	id := e.oauthServer(f, "sentry", nil)

	st := e.lanStart(id)
	if st.RedirectURI != lanRedirect {
		t.Fatalf("redirectUri = %q", st.RedirectURI)
	}
	u, _ := url.Parse(st.URL)
	if u.Query().Get("redirect_uri") != lanRedirect {
		t.Fatalf("authorize redirect_uri = %q", u.Query().Get("redirect_uri"))
	}
	cb := e.authorize(st.URL)
	if !strings.HasPrefix(cb, lanRedirect+"?") {
		t.Fatalf("callback = %q", cb)
	}

	// Browser on another machine: the loopback page can't load, the owner pastes its address.
	var s mcpJSON
	e.json("POST", "/api/mcp/servers/"+id+"/oauth/complete", jsonStr(map[string]string{"url": cb}), 200, &s)
	if o := e.oauthGet(id); o.OAuth == nil || o.OAuth.Status != "connected" {
		t.Fatalf("after paste: %+v", o.OAuth)
	}
	if e.storedToken(id) == nil {
		t.Fatal("no token stored")
	}
	// Single use.
	e.json("POST", "/api/mcp/servers/"+id+"/oauth/complete", jsonStr(map[string]string{"url": cb}), 400, nil)
}

func TestOAuthLANCallbackReturnsToHubAddress(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	id := e.oauthServer(f, "sentry", nil)

	cb := e.authorize(e.lanStart(id).URL)
	// Browser on the hub's machine: 127.0.0.1:8090 reaches the hub (here: the test server).
	code, loc, body := e.callback(strings.Replace(cb, "http://127.0.0.1:8090", e.ts.URL, 1))
	if code != http.StatusFound || loc != "http://192.168.2.114:8090/mcp-servers/"+id+"?oauth=connected" {
		t.Fatalf("callback = %d %q %s", code, loc, body)
	}
}

func TestOAuthCompleteRejects(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	a := e.oauthServer(f, "a", nil)
	b := e.oauthServer(f, "b", nil)

	e.json("POST", "/api/mcp/servers/"+a+"/oauth/complete", jsonStr(map[string]string{"url": "http://127.0.0.1:8090/x"}), 400, nil)
	e.json("POST", "/api/mcp/servers/"+a+"/oauth/complete", jsonStr(map[string]string{"url": "code=x&state=unknown"}), 400, nil)

	// An answer for server a can't complete server b.
	cb := e.authorize(e.lanStart(a).URL)
	e.json("POST", "/api/mcp/servers/"+b+"/oauth/complete", jsonStr(map[string]string{"url": cb}), 400, nil)
	if o := e.oauthGet(b); o.OAuth.Status != "disconnected" {
		t.Fatalf("b = %+v", o.OAuth)
	}
}
