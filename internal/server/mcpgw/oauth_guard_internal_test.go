package mcpgw

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestCheckPublicIP(t *testing.T) {
	for _, tc := range []struct {
		ip string
		ok bool
	}{
		{"10.0.0.5", false}, {"192.168.1.1", false}, {"172.16.0.1", false}, {"169.254.169.254", false},
		{"::ffff:10.0.0.1", false}, {"100.64.0.1", false}, {"fd00::1", false}, {"fe80::1", false},
		{"0.0.0.0", false}, {"::", false}, {"224.0.0.1", false},
		{"127.0.0.1", true}, {"::1", true}, {"8.8.8.8", true}, {"2606:4700::1111", true},
	} {
		if err := checkPublicIP(netip.MustParseAddr(tc.ip)); (err == nil) != tc.ok {
			t.Errorf("checkPublicIP(%s) = %v, want ok=%v", tc.ip, err, tc.ok)
		}
	}
}

func TestSafeEndpoint(t *testing.T) {
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"https://auth.example.com/revoke", true}, {"http://127.0.0.1:8080/revoke", true},
		{"http://localhost/revoke", true}, {"http://[::1]/token", true},
		{"http://auth.example.com/revoke", false}, {"http://10.0.0.5/revoke", false},
		{"https://10.0.0.5/revoke", false}, {"https://169.254.169.254/x", false},
		{"https://[::ffff:10.0.0.1]/x", false}, {"http://cliproxy:8317/v0", false},
		{"", false}, {"javascript:alert(1)", false},
	} {
		if got := safeEndpoint(tc.url); got != tc.ok {
			t.Errorf("safeEndpoint(%q) = %v, want %v", tc.url, got, tc.ok)
		}
	}
}

// The OAuth HTTP clients refuse non-public addresses at dial time, so a
// hostname that resolves to one (here: the literal IP the resolver would
// return) is never reached.
func TestOAuthClientsRefusePrivateDial(t *testing.T) {
	for _, target := range []string{"http://10.0.0.5:9/token", "http://192.168.1.1:9/token",
		"http://169.254.169.254/latest", "http://[::ffff:10.0.0.1]:9/token"} {
		start := time.Now()
		_, err := tokenClient(5*time.Second).Post(target, "application/x-www-form-urlencoded", strings.NewReader("x=1"))
		if err == nil || !strings.Contains(err.Error(), "non-public address") {
			t.Fatalf("token client %s: err = %v", target, err)
		}
		_, err = discoveryClient().Get(target)
		if err == nil || !strings.Contains(err.Error(), "non-public address") {
			t.Fatalf("discovery client %s: err = %v", target, err)
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("%s: refusal took %s", target, el)
		}
	}
	// A refresh against such a token endpoint fails without reaching it.
	conf := &oauth2.Config{ClientID: "c", Endpoint: oauth2.Endpoint{TokenURL: "http://10.0.0.5:9/token"}}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, tokenClient(5*time.Second))
	_, err := conf.TokenSource(ctx, &oauth2.Token{RefreshToken: "rt", Expiry: time.Now().Add(-time.Hour)}).Token()
	if err == nil || !strings.Contains(err.Error(), "non-public address") {
		t.Fatalf("refresh err = %v", err)
	}
}

func TestLoopbackCallback(t *testing.T) {
	for in, want := range map[string]string{
		"http://192.168.2.114:8090":   "http://127.0.0.1:8090",
		"http://hub.lan":              "http://127.0.0.1:80",
		"http://hub.lan:8080/aihead/": "http://127.0.0.1:8080/aihead",
		"https://hub.example.com":     "https://hub.example.com",
		"http://localhost:8090":       "http://localhost:8090",
		"http://127.0.0.1:8090":       "http://127.0.0.1:8090",
		"http://[::1]:8090":           "http://[::1]:8090",
	} {
		if got := loopbackCallback(in); got != want {
			t.Errorf("loopbackCallback(%q) = %q, want %q", in, got, want)
		}
	}
}
