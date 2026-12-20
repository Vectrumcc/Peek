package daemon

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/johannSo/ai-head/internal/cli/config"
	"github.com/johannSo/ai-head/internal/cli/hubclient"
	"github.com/johannSo/ai-head/internal/protocol"
)

func fast(o Options) Options {
	o.Debounce = 30 * time.Millisecond
	o.PollEvery = time.Hour
	o.MinBackoff = 10 * time.Millisecond
	o.MaxBackoff = 40 * time.Millisecond
	if o.Jitter == nil {
		o.Jitter = func(d time.Duration) time.Duration { return d }
	}
	return o
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 1000; i++ {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func okSync(n *atomic.Int32) func(context.Context) (Outcome, error) {
	return func(context.Context) (Outcome, error) { n.Add(1); return Outcome{}, nil }
}

func TestDaemonSyncsOnEvent(t *testing.T) {
	var syncs atomic.Int32
	events := make(chan string)
	o := fast(Options{
		Events: func(ctx context.Context, on func(string)) error {
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case e := <-events:
					on(e)
				}
			}
		},
		Sync: okSync(&syncs),
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, o) }()

	waitFor(t, "initial sync", func() bool { return syncs.Load() == 1 })
	events <- "ping"
	time.Sleep(80 * time.Millisecond)
	if syncs.Load() != 1 {
		t.Fatal("ping must not sync")
	}
	// A burst inside the debounce window coalesces into one sync.
	for i := 0; i < 5; i++ {
		events <- "state-changed"
	}
	waitFor(t, "event sync", func() bool { return syncs.Load() == 2 })
	time.Sleep(100 * time.Millisecond)
	if n := syncs.Load(); n != 2 {
		t.Fatalf("syncs = %d, want 2 (debounced)", n)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDaemonReconnects(t *testing.T) {
	var syncs, connects atomic.Int32
	o := fast(Options{
		Events: func(ctx context.Context, on func(string)) error {
			n := connects.Add(1)
			if n == 1 {
				return fmt.Errorf("event stream closed: %w", io.EOF)
			}
			on("ping") // first event after a reconnect triggers a catch-up sync
			<-ctx.Done()
			return ctx.Err()
		},
		Sync: okSync(&syncs),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, o)
	waitFor(t, "reconnect", func() bool { return connects.Load() >= 2 })
	waitFor(t, "catch-up sync", func() bool { return syncs.Load() == 2 })
}

func TestDaemonBackoffGrowsAndResets(t *testing.T) {
	var mu sync.Mutex
	var waits []time.Duration
	var connects atomic.Int32
	o := fast(Options{
		Events: func(ctx context.Context, on func(string)) error {
			connects.Add(1)
			return io.ErrUnexpectedEOF
		},
		Sync: okSync(new(atomic.Int32)),
		Jitter: func(d time.Duration) time.Duration {
			mu.Lock()
			waits = append(waits, d)
			mu.Unlock()
			return time.Millisecond
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, o)
	waitFor(t, "5 attempts", func() bool { return connects.Load() >= 5 })
	mu.Lock()
	defer mu.Unlock()
	want := []time.Duration{10, 20, 40, 40}
	for i, w := range want {
		if waits[i] != w*time.Millisecond {
			t.Fatalf("waits = %v", waits)
		}
	}
}

func TestDaemonUnauthorizedStops(t *testing.T) {
	o := fast(Options{
		Events: func(context.Context, func(string)) error { return hubclient.ErrUnauthorized },
		Sync:   okSync(new(atomic.Int32)),
	})
	err := Run(context.Background(), o)
	if err != hubclient.ErrUnauthorized {
		t.Fatalf("err = %v", err)
	}
	o = fast(Options{
		Events: func(ctx context.Context, _ func(string)) error { <-ctx.Done(); return ctx.Err() },
		Sync: func(context.Context) (Outcome, error) {
			return Outcome{}, fmt.Errorf("fetch desired state: %w", hubclient.ErrUnauthorized)
		},
	})
	if err := Run(context.Background(), o); err == nil || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("err = %v", err)
	}
}

func TestDaemonSelfUpdateExits(t *testing.T) {
	var got string
	o := fast(Options{
		Events: func(ctx context.Context, _ func(string)) error { <-ctx.Done(); return ctx.Err() },
		Sync:   func(context.Context) (Outcome, error) { return Outcome{Latest: "v9.9.9"}, nil },
		Update: func(_ context.Context, latest string) (bool, error) { got = latest; return true, nil },
	})
	if err := Run(context.Background(), o); err != ErrUpdated || got != "v9.9.9" {
		t.Fatalf("err=%v latest=%q", err, got)
	}
}

func TestDaemonLogsSummary(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	o := fast(Options{
		Events: func(ctx context.Context, _ func(string)) error { <-ctx.Done(); return ctx.Err() },
		Sync: func(context.Context) (Outcome, error) {
			return Outcome{Report: protocol.SyncReport{Results: []protocol.ItemResult{
				{Harness: "codex", Kind: "skill", Name: "a", Action: "installed"},
				{Harness: "codex", Kind: "mcp", Name: "b", Action: "conflict", Message: "exists"},
			}}}, nil
		},
		Logf: func(f string, a ...any) { mu.Lock(); lines = append(lines, fmt.Sprintf(f, a...)); mu.Unlock() },
	})
	ctx, cancel := context.WithCancel(context.Background())
	go Run(ctx, o)
	waitFor(t, "log", func() bool { mu.Lock(); defer mu.Unlock(); return len(lines) >= 2 })
	cancel()
	mu.Lock()
	defer mu.Unlock()
	all := strings.Join(lines, "\n")
	if !strings.Contains(all, "1 conflict, 1 installed") || !strings.Contains(all, "conflict: codex mcp b: exists") {
		t.Fatalf("log:\n%s", all)
	}
}

type call struct {
	name string
	args string
}

func fakeSystemd(t *testing.T, haveCtl bool) (*Systemd, *[]call) {
	var calls []call
	s := &Systemd{
		UnitDir: filepath.Join(t.TempDir(), "systemd", "user"),
		LookPath: func(string) (string, error) {
			if haveCtl {
				return "/usr/bin/systemctl", nil
			}
			return "", os.ErrNotExist
		},
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, call{name, strings.Join(args, " ")})
			return nil, nil
		},
	}
	return s, &calls
}

func TestUnitFileContent(t *testing.T) {
	u := UnitFile("/home/me/.local/bin/aihead", nil)
	for _, want := range []string{
		"ExecStart=/home/me/.local/bin/aihead daemon\n", "Restart=always\n", "RestartSec=5\n",
		"RestartPreventExitStatus=3\n", "WantedBy=default.target\n",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("unit lacks %q:\n%s", want, u)
		}
	}
	if strings.Contains(u, "Environment=") {
		t.Errorf("unexpected env:\n%s", u)
	}
	if q := UnitFile("/opt/my dir/aihead", nil); !strings.Contains(q, `ExecStart="/opt/my dir/aihead" daemon`) {
		t.Errorf("path with space not quoted:\n%s", q)
	}
}

func TestUnitFileEnvironment(t *testing.T) {
	u := UnitFile("/bin/aihead", []EnvVar{{"PATH", "/home/me/.local/bin:/usr/bin"}, {"CODEX_HOME", `/w ei"rd\100%`}})
	for _, want := range []string{
		"Environment=\"PATH=/home/me/.local/bin:/usr/bin\"\n",
		`Environment="CODEX_HOME=/w ei\"rd\\100%%"` + "\n",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("unit lacks %q:\n%s", want, u)
		}
	}
	if strings.Index(u, "Environment=") > strings.Index(u, "ExecStart=") || !strings.Contains(u, "[Service]\nEnvironment=") {
		t.Errorf("env not in [Service]:\n%s", u)
	}
}

func TestInstallCapturesEnvironment(t *testing.T) {
	s, _ := fakeSystemd(t, true)
	env := map[string]string{
		"PATH": "/home/me/.local/bin:/usr/bin", "CLAUDE_CONFIG_DIR": "/home/me/.cc",
		"XDG_DATA_HOME": "/home/me/data", "HOME": "/home/me", "AWS_SECRET": "x", "XDG_CONFIG_HOME": "bad\nvalue",
	}
	s.Getenv = func(k string) string { return env[k] }
	if err := s.Install(context.Background(), "/bin/aihead"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(s.UnitPath())
	u := string(b)
	for _, want := range []string{`Environment="PATH=/home/me/.local/bin:/usr/bin"`, `Environment="CLAUDE_CONFIG_DIR=/home/me/.cc"`, `Environment="XDG_DATA_HOME=/home/me/data"`} {
		if !strings.Contains(u, want) {
			t.Errorf("unit lacks %q:\n%s", want, u)
		}
	}
	for _, bad := range []string{"CODEX_HOME", "AWS_SECRET", "HOME=/home/me\"", "XDG_CONFIG_HOME"} {
		if strings.Contains(u, bad) {
			t.Errorf("unit has %q:\n%s", bad, u)
		}
	}
	// Re-login rewrites the unit with the new environment.
	env["PATH"] = "/new/bin"
	if err := s.Install(context.Background(), "/bin/aihead"); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(s.UnitPath())
	if !strings.Contains(string(b), `Environment="PATH=/new/bin"`) || strings.Contains(string(b), ".local/bin") {
		t.Fatalf("unit not rewritten:\n%s", b)
	}
}

func TestSystemdInstallUninstall(t *testing.T) {
	s, calls := fakeSystemd(t, true)
	if err := s.Install(context.Background(), "/bin/aihead"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.UnitPath())
	if err != nil || !strings.Contains(string(b), "ExecStart=/bin/aihead daemon") {
		t.Fatalf("unit: %v %s", err, b)
	}
	want := []call{{"systemctl", "--user daemon-reload"}, {"systemctl", "--user enable --now aihead.service"}, {"systemctl", "--user restart aihead.service"}}
	if fmt.Sprint(*calls) != fmt.Sprint(want) {
		t.Fatalf("calls = %v", *calls)
	}
	*calls = nil
	if err := s.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	want = []call{{"systemctl", "--user disable --now aihead.service"}, {"systemctl", "--user daemon-reload"}}
	if fmt.Sprint(*calls) != fmt.Sprint(want) {
		t.Fatalf("uninstall calls = %v", *calls)
	}
	if _, err := os.Stat(s.UnitPath()); !os.IsNotExist(err) {
		t.Fatal("unit not removed")
	}
	// Nothing installed: no systemctl at all.
	*calls = nil
	if err := s.Uninstall(context.Background()); err != nil || len(*calls) != 0 {
		t.Fatalf("noop uninstall: %v %v", err, *calls)
	}
}

func TestSystemdUnavailable(t *testing.T) {
	s, calls := fakeSystemd(t, false)
	if err := s.Install(context.Background(), "/bin/aihead"); err != ErrSystemdUnavailable {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(s.UnitPath()); err != nil {
		t.Fatal("unit file should still be written for manual install")
	}
	if len(*calls) != 0 {
		t.Fatalf("calls = %v", *calls)
	}
	if err := s.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.UnitPath()); !os.IsNotExist(err) {
		t.Fatal("unit not removed")
	}
}

func TestDaemonReconnectsAfterServerClose(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := conns.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: ping\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		if n == 1 {
			return // close the stream
		}
		fmt.Fprint(w, "event: state-changed\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	client := hubclient.New(config.Config{Server: srv.URL, Token: "t"})
	var syncs atomic.Int32
	o := fast(Options{Events: client.Events, Sync: okSync(&syncs)})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, o)
	waitFor(t, "second connection", func() bool { return conns.Load() >= 2 })
	waitFor(t, "sync after reconnect", func() bool { return syncs.Load() >= 2 })
}

func TestDaemonBackoffResetsAfterStableConnection(t *testing.T) {
	var mu sync.Mutex
	var waits []time.Duration
	var connects atomic.Int32
	o := fast(Options{
		// Wide margins on both sides: instant failures stay far below
		// StableAfter, the long connection far above it.
		StableAfter: 250 * time.Millisecond,
		MaxBackoff:  80 * time.Millisecond,
		Events: func(ctx context.Context, on func(string)) error {
			if connects.Add(1) == 4 {
				time.Sleep(600 * time.Millisecond) // a connection that lasted
			}
			return io.ErrUnexpectedEOF
		},
		Sync: okSync(new(atomic.Int32)),
		Jitter: func(d time.Duration) time.Duration {
			mu.Lock()
			waits = append(waits, d)
			mu.Unlock()
			return time.Millisecond
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, o)
	waitFor(t, "6 attempts", func() bool { return connects.Load() >= 6 })
	mu.Lock()
	defer mu.Unlock()
	want := []time.Duration{10, 20, 40, 10, 20} // attempt 4 was stable: back to the minimum
	for i, w := range want {
		if waits[i] != w*time.Millisecond {
			t.Fatalf("waits = %v", waits)
		}
	}
}

func TestUninstallWarnsWhenDisableFails(t *testing.T) {
	s, _ := fakeSystemd(t, true)
	if err := s.Install(context.Background(), "/bin/aihead"); err != nil {
		t.Fatal(err)
	}
	s.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "disable") {
			return nil, fmt.Errorf("no user session")
		}
		return nil, nil
	}
	var warned string
	s.Logf = func(f string, a ...any) { warned = fmt.Sprintf(f, a...) }
	if err := s.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warned, "no user session") {
		t.Fatalf("warned = %q", warned)
	}
}
