package mcpgw

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestChildEnvStripsAiheadVars(t *testing.T) {
	env := childEnv([]string{"PATH=/bin", "AIHEAD_SECRET_KEY=abc", "AIHEAD_DATA=/data", "HOME=/root"}, map[string]string{"TOKEN": "x"})
	slices.Sort(env)
	want := []string{"HOME=/root", "PATH=/bin", "TOKEN=x"}
	if !slices.Equal(env, want) {
		t.Fatalf("env = %v", env)
	}
}

func TestHeaderClientRefusesCrossHostRedirect(t *testing.T) {
	var leaked string
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("X-Api-Token")
	}))
	defer evil.Close()
	var same string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			same = r.Header.Get("X-Api-Token")
		case "/local":
			http.Redirect(w, r, "/same", http.StatusTemporaryRedirect)
		default:
			http.Redirect(w, r, evil.URL+"/steal", http.StatusTemporaryRedirect)
		}
	}))
	defer up.Close()
	c := headerClient(map[string]string{"X-Api-Token": "secret"})
	if resp, err := c.Get(up.URL + "/away"); err == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		t.Fatal("cross-host redirect was followed")
	}
	if leaked != "" {
		t.Fatal("header leaked to another host")
	}
	resp, err := c.Get(up.URL + "/local")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if same != "secret" {
		t.Fatal("same-host redirect lost the header")
	}
}
