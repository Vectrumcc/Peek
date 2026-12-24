// Package login implements the device-code login flow.
package login

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/johannSo/Peek/internal/cli/config"
	"github.com/johannSo/Peek/internal/cli/hubclient"
	"github.com/johannSo/Peek/internal/protocol"
	"github.com/johannSo/Peek/internal/version"
)

// Options are the user-supplied login flags.
type Options struct {
	Server   string
	Name     string // device hostname override shown on the approval screen
	CAFile   string
	NoDaemon bool
}

// PostLoginOptions is handed to the PostLogin hook.
type PostLoginOptions struct {
	Config   config.Config
	NoDaemon bool
}

// Deps are the injectable collaborators of Run.
type Deps struct {
	Out         io.Writer
	Detect      func() []protocol.Harness
	PostLogin   func(ctx context.Context, o PostLoginOptions) error
	OpenBrowser func(url string)
	Hostname    func() (string, error)
	// PollEvery overrides the server-provided poll interval when non-zero.
	PollEvery time.Duration
	// SlowDownStep is added to the poll interval on every 429 or
	// slow_down answer (RFC 8628); default 5s.
	SlowDownStep time.Duration
}

const maxPollFailures = 5

// Run performs the device flow and saves the config on approval.
func Run(ctx context.Context, opts Options, d Deps) error {
	if d.Out == nil {
		d.Out = io.Discard
	}
	if d.Hostname == nil {
		d.Hostname = os.Hostname
	}
	prev, prevErr := config.Load()
	if opts.Server == "" && prevErr == nil {
		opts.Server = prev.Server
		if opts.CAFile == "" {
			opts.CAFile = prev.CAFile
		}
	}
	if opts.Server == "" {
		return errors.New("which hub? run `peek login --server http://<hub>:8080`")
	}
	server := hubclient.NormalizeServer(opts.Server)
	if opts.CAFile != "" {
		abs, err := filepath.Abs(opts.CAFile)
		if err != nil {
			return fmt.Errorf("resolve --cacert: %w", err)
		}
		opts.CAFile = abs
	}

	host, _ := d.Hostname()
	var harnesses []protocol.Harness
	if d.Detect != nil {
		harnesses = d.Detect()
	}

	// Re-login to the same hub reconnects the existing device.
	var previousToken string
	if prevErr == nil && prev.Token != "" && sameHub(prev.Server, server) {
		previousToken = prev.Token
	}

	hub := hubclient.New(config.Config{Server: server, CAFile: opts.CAFile})
	code, err := hub.DeviceCode(ctx, hubclient.DeviceCodeInfo{
		Hostname: host, OS: runtime.GOOS, Arch: runtime.GOARCH,
		CLIVersion: version.Version, Harnesses: harnesses, PreviousToken: previousToken,
	})
	if err != nil {
		return fmt.Errorf("request device code: %w", err)
	}

	fmt.Fprintf(d.Out, "Open %s and confirm code %s\n", code.VerificationURI, code.UserCode)
	fmt.Fprintf(d.Out, "Or open directly: %s\n", code.VerificationURIComplete)
	if opts.Name != "" {
		fmt.Fprintf(d.Out, "Name it %q when approving.\n", opts.Name)
	}
	if d.OpenBrowser != nil {
		d.OpenBrowser(code.VerificationURIComplete)
	}
	fmt.Fprintln(d.Out, "Waiting for approval...")

	interval := time.Duration(code.Interval) * time.Second
	if d.PollEvery > 0 {
		interval = d.PollEvery
	}
	if interval <= 0 {
		interval = 5 * time.Second
	}
	if d.SlowDownStep <= 0 {
		d.SlowDownStep = 5 * time.Second
	}
	parent := ctx
	failures := 0
	if code.ExpiresIn > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(code.ExpiresIn)*time.Second)
		defer cancel()
	}

	req := protocol.DeviceTokenRequest{
		DeviceCode: code.DeviceCode, Hostname: host, OS: runtime.GOOS, Arch: runtime.GOARCH,
		CLIVersion: version.Version, Harnesses: harnesses,
	}
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errors.New("login timed out: code expired")
			}
			return ctx.Err()
		case <-time.After(interval):
		}
		resp, err := hub.DeviceToken(ctx, req)
		if err != nil {
			if ctx.Err() != nil {
				continue // handled by the select above
			}
			var he *hubclient.HTTPError
			if errors.As(err, &he) && (he.Status == http.StatusTooManyRequests || he.Message == "slow_down") {
				// Rate limited: back off and keep waiting, never abort.
				interval += d.SlowDownStep
				continue
			}
			if failures++; failures >= maxPollFailures || errors.As(err, &he) && he.Status >= 400 && he.Status < 500 {
				return fmt.Errorf("poll for approval: %w", err)
			}
			continue
		}
		failures = 0
		switch resp.Status {
		case "pending":
		case "slow_down":
			interval += d.SlowDownStep
		case "approved":
			cfg := config.Config{
				Server: server, Token: resp.Token, DeviceID: resp.DeviceID,
				DeviceName: resp.DeviceName, CAFile: opts.CAFile,
			}
			if err := config.Save(cfg); err != nil {
				return fmt.Errorf("save config: %w", err)
			}
			if resp.Relinked {
				fmt.Fprintf(d.Out, "Reconnected as existing device %q.\n", cfg.DeviceName)
			} else {
				fmt.Fprintf(d.Out, "Logged in as device %q.\n", cfg.DeviceName)
			}
			if d.PostLogin != nil {
				return d.PostLogin(parent, PostLoginOptions{Config: cfg, NoDaemon: opts.NoDaemon})
			}
			return nil
		case "denied":
			return errors.New("login denied in the hub")
		case "expired":
			return errors.New("login code expired; run `peek login` again")
		default:
			return fmt.Errorf("unexpected status %q from hub", resp.Status)
		}
	}
}

// sameHub reports whether two server URLs have the same scheme and host.
func sameHub(a, b string) bool {
	ua, err1 := url.Parse(hubclient.NormalizeServer(a))
	ub, err2 := url.Parse(hubclient.NormalizeServer(b))
	if err1 != nil || err2 != nil || ua.Host == "" {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}

// OpenBrowser tries xdg-open without blocking; failures are ignored. It does
// nothing on headless sessions.
func OpenBrowser(url string) {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return
	}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return
	}
	cmd := exec.Command("xdg-open", url)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	if err := cmd.Start(); err != nil {
		return
	}
	go func() { _ = cmd.Wait() }()
}
