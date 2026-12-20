package settings_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/johannSo/ai-head/internal/server"
)

func TestSettingsAPI(t *testing.T) {
	s, err := server.New(server.Config{DataDir: t.TempDir(), PublicURL: "http://env.example/",
		DistFS: fstest.MapFS{"index.html": {Data: []byte("spa")}}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); s.MCP.Close(); s.DB.SQL.Close() })
	var cookie *http.Cookie
	do := func(method, path, body string) (int, map[string]any) {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if cookie != nil {
			req.AddCookie(cookie)
			req.Header.Set("X-Requested-With", "aihead")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		for _, c := range resp.Cookies() {
			if c.Name == "aihead_session" {
				cookie = c
			}
		}
		b, _ := io.ReadAll(resp.Body)
		m := map[string]any{}
		json.Unmarshal(b, &m)
		return resp.StatusCode, m
	}
	do("POST", "/api/setup", `{"username":"owner","password":"supersecret","setupCode":"`+s.SetupCode()+`"}`)

	_, m := do("GET", "/api/settings", "")
	if m["publicUrl"] != "" || m["gitPollMinutes"] != float64(60) || m["effectivePublicUrl"] != "http://env.example" {
		t.Fatalf("%v", m)
	}
	for _, bad := range []string{`{"publicUrl":"ftp://x"}`, `{"publicUrl":"http://x/path"}`, `{"publicUrl":"nohost"}`,
		`{"gitPollMinutes":4}`, `{"gitPollMinutes":1441}`} {
		if code, _ := do("PUT", "/api/settings", bad); code != 400 {
			t.Fatalf("%s -> %d", bad, code)
		}
	}
	ch, unsub := s.Events.Subscribe("dev1")
	defer unsub()
	notified := func() bool {
		select {
		case <-ch:
			return true
		case <-time.After(200 * time.Millisecond):
			return false
		}
	}
	code, m := do("PUT", "/api/settings", `{"publicUrl":"https://hub.example.com/","gitPollMinutes":15}`)
	if !notified() {
		t.Fatal("public URL change did not notify devices")
	}
	if do("PUT", "/api/settings", `{"publicUrl":"https://hub.example.com","gitPollMinutes":20}`); notified() {
		t.Fatal("unchanged public URL notified devices")
	}
	do("PUT", "/api/settings", `{"gitPollMinutes":15}`)
	if code != 200 || m["publicUrl"] != "https://hub.example.com" || m["gitPollMinutes"] != float64(15) ||
		m["effectivePublicUrl"] != "https://hub.example.com" {
		t.Fatalf("%d %v", code, m)
	}
	// partial update keeps the other value; clearing falls back to env
	_, m = do("PUT", "/api/settings", `{"publicUrl":""}`)
	if m["gitPollMinutes"] != float64(15) || m["effectivePublicUrl"] != "http://env.example" {
		t.Fatalf("%v", m)
	}
}

// The effective public URL takes its scheme from X-Forwarded-Proto only when
// the request came from a trusted proxy.
func TestEffectivePublicURLForwardedProto(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted []netip.Prefix
		want    string
	}{
		{"untrusted", nil, "http://hub.example"},
		{"trusted", []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}, "https://hub.example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := server.New(server.Config{DataDir: t.TempDir(), TrustedProxies: tc.trusted,
				DistFS: fstest.MapFS{"index.html": {Data: []byte("spa")}}})
			if err != nil {
				t.Fatal(err)
			}
			ts := httptest.NewServer(s.Handler())
			t.Cleanup(func() { ts.Close(); s.MCP.Close(); s.DB.SQL.Close() })
			do := func(method, path, body string, cookie *http.Cookie) (*http.Response, map[string]any) {
				req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
				req.Host = "hub.example"
				req.Header.Set("X-Forwarded-Proto", "https")
				if cookie != nil {
					req.AddCookie(cookie)
				}
				req.Header.Set("X-Requested-With", "aihead")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				b, _ := io.ReadAll(resp.Body)
				m := map[string]any{}
				json.Unmarshal(b, &m)
				return resp, m
			}
			resp, _ := do("POST", "/api/setup", `{"username":"owner","password":"supersecret","setupCode":"`+s.SetupCode()+`"}`, nil)
			var cookie *http.Cookie
			for _, c := range resp.Cookies() {
				if c.Name == "aihead_session" {
					cookie = c
				}
			}
			_, m := do("GET", "/api/settings", "", cookie)
			if m["effectivePublicUrl"] != tc.want {
				t.Fatalf("effectivePublicUrl = %v, want %s", m["effectivePublicUrl"], tc.want)
			}
		})
	}
}
