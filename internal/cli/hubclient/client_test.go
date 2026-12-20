package hubclient

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/johannSo/ai-head/internal/cli/config"
)

func TestUnauthorizedError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"no"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := New(config.Config{Server: srv.URL, Token: "aih_dev_bad"})
	if _, err := c.State(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("State err = %v", err)
	}
	err := c.Events(context.Background(), func(string) {})
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Events err = %v", err)
	}
}

func TestStateSendsBearerAndUserAgent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer aih_dev_ok" || !strings.HasPrefix(r.UserAgent(), "aihead/") {
			http.Error(w, "bad headers", 400)
			return
		}
		fmt.Fprint(w, `{"revision":"r1"}`)
	}))
	defer srv.Close()
	st, err := New(config.Config{Server: srv.URL, Token: "aih_dev_ok"}).State(context.Background())
	if err != nil || st.Revision != "r1" {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

func TestDownloadSkillUsesConfiguredServer(t *testing.T) {
	// The hub's public URL names another host: only its path and query are
	// used, joined onto the server this device logged in with.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "wrong host", 400)
	}))
	defer other.Close()
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer t" || r.URL.Path != "/api/agent/skills/x/abc.tar.gz" || r.URL.RawQuery != "v=1" {
			http.Error(w, "bad "+r.URL.String(), 400)
			return
		}
		fmt.Fprint(w, "data")
	}))
	defer hub.Close()
	c := New(config.Config{Server: hub.URL, Token: "t"})
	for _, u := range []string{other.URL + "/api/agent/skills/x/abc.tar.gz?v=1", "/api/agent/skills/x/abc.tar.gz?v=1"} {
		b, err := c.DownloadSkill(context.Background(), u)
		if err != nil || string(b) != "data" {
			t.Fatalf("%s: b=%q err=%v", u, b, err)
		}
	}
}

func TestEventsParsesFramesAndStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": hello\n\nevent: ping\ndata: {}\n\nevent: state-changed\ndata: {\"revision\":\"x\"}\n\n")
		fl.Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := New(config.Config{Server: srv.URL, Token: "t"})

	ctx, cancel := context.WithCancel(context.Background())
	var got []string
	done := make(chan error, 1)
	go func() {
		done <- c.Events(ctx, func(n string) {
			got = append(got, n)
			if len(got) == 2 {
				cancel()
			}
		})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Events did not return")
	}
	if strings.Join(got, ",") != "ping,state-changed" {
		t.Fatalf("got %v", got)
	}
}

func TestEventsStreamEndIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "event: ping\ndata: {}\n\n")
	}))
	defer srv.Close()
	err := New(config.Config{Server: srv.URL}).Events(context.Background(), func(string) {})
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestCustomCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"revision":"tls"}`)
	}))
	defer srv.Close()

	if _, err := New(config.Config{Server: srv.URL}).State(context.Background()); err == nil {
		t.Fatal("expected certificate error without CA")
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(ca, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := New(config.Config{Server: srv.URL, CAFile: ca}).State(context.Background())
	if err != nil || st.Revision != "tls" {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	if _, err := New(config.Config{Server: srv.URL, CAFile: "/nonexistent"}).State(context.Background()); err == nil {
		t.Fatal("expected CA read error")
	}
}

func TestNormalizeServer(t *testing.T) {
	for in, want := range map[string]string{
		"hub.local:8080/": "http://hub.local:8080",
		"https://hub.x//": "https://hub.x",
		" http://a.b ":    "http://a.b",
		"":                "",
	} {
		if got := NormalizeServer(in); got != want {
			t.Errorf("NormalizeServer(%q) = %q, want %q", in, got, want)
		}
	}
}
