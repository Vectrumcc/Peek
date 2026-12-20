package server_test

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/johannSo/ai-head/internal/server"
	"github.com/johannSo/ai-head/internal/server/aiproxy"
	"github.com/johannSo/ai-head/internal/server/crypto"
)

func TestShutdownEndsDeviceStreamsPromptly(t *testing.T) {
	s, err := server.New(server.Config{DataDir: t.TempDir(), DistFS: fstest.MapFS{"index.html": {Data: []byte("spa")}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.SQL.Exec(`INSERT INTO devices(id,name,token_hash,harnesses,created_at) VALUES('d1','box',?,'[]',1)`,
		crypto.HashToken("aih_dev_tok")); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()

	req, _ := http.NewRequest("GET", "http://"+ln.Addr().String()+"/api/agent/events", nil)
	req.Header.Set("Authorization", "Bearer aih_dev_tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	line, _ := bufio.NewReader(resp.Body).ReadString('\n')
	if !strings.HasPrefix(line, "event: state-changed") {
		t.Fatalf("first line = %q", line)
	}

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("shutdown took %v", d)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("shutdown stalled with a connected device")
	}
}

func TestSidecarSetupFailureIsReported(t *testing.T) {
	dir := t.TempDir()
	blocker := dir + "/file"
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// CLIProxyDir below a regular file: writing config.yaml must fail.
	s, err := server.New(server.Config{DataDir: dir + "/data", CLIProxyURL: "http://127.0.0.1:1", CLIProxyDir: blocker + "/sub",
		DistFS: fstest.MapFS{"index.html": {Data: []byte("spa")}}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.SQL.Close()
	st := aiproxy.Status(s.Deps)
	if !st.Configured || st.Healthy || !strings.HasPrefix(st.Error, "sidecar setup failed") {
		t.Fatalf("%+v", st)
	}
}

func TestInvalidPublicURLFailsStartupNamingVariable(t *testing.T) {
	for _, u := range []string{"hub.example.com", "ftp://hub", "http://hub/app", "http://hub?x=1", "http://hub#f", "/relative"} {
		_, err := server.New(server.Config{DataDir: t.TempDir(), PublicURL: u})
		if err == nil || !strings.Contains(err.Error(), "AIHEAD_PUBLIC_URL") {
			t.Errorf("PublicURL %q: err = %v, want one naming AIHEAD_PUBLIC_URL", u, err)
		}
	}
	for _, u := range []string{"", "https://hub.example.com", "http://hub:8080/"} {
		s, err := server.New(server.Config{DataDir: t.TempDir(), PublicURL: u})
		if err != nil {
			t.Errorf("PublicURL %q rejected: %v", u, err)
			continue
		}
		s.Close()
	}
}

func TestSetupCodeLoggedOnlyWhenLoggerSet(t *testing.T) {
	var lines []string
	logf := func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	s, err := server.New(server.Config{DataDir: t.TempDir(), Logf: logf})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(lines) != 1 || !strings.Contains(lines[0], s.SetupCode()) {
		t.Fatalf("log lines = %q, want exactly one with the setup code", lines)
	}
	quiet, err := server.New(server.Config{DataDir: t.TempDir()}) // nil Logf: silent
	if err != nil {
		t.Fatal(err)
	}
	quiet.Close()
}

func TestRunClosesDBOnceAndCloseIsIdempotent(t *testing.T) {
	s, err := server.New(server.Config{DataDir: t.TempDir(), Addr: "256.0.0.1:0"}) // cannot listen
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Run(context.Background()); err == nil {
		t.Fatal("Run on a bad address returned nil")
	}
	if err := s.DB.SQL.Ping(); err == nil {
		t.Fatal("DB still open after a failed Run")
	}
	s.Close() // second close is a no-op, must not panic
}
