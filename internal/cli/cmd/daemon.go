package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/johannSo/Peek/internal/cli/config"
	"github.com/johannSo/Peek/internal/cli/daemon"
	"github.com/johannSo/Peek/internal/cli/hubclient"
	"github.com/johannSo/Peek/internal/cli/login"
	"github.com/johannSo/Peek/internal/cli/selfupdate"
	"github.com/johannSo/Peek/internal/cli/syncer"
	"github.com/johannSo/Peek/internal/protocol"
)

// DaemonCtl installs and removes the background service.
type DaemonCtl interface {
	Install(ctx context.Context, binPath string) error
	Uninstall(ctx context.Context) error
	UnitPath() string
	// Lingering reports whether the user's services keep running without a
	// login session; EnableLinger turns that on.
	Lingering(ctx context.Context) bool
	EnableLinger(ctx context.Context) error
}

func (d Deps) daemon() DaemonCtl {
	if d.Daemon != nil {
		return d.Daemon
	}
	return daemon.NewSystemd()
}

func (d Deps) exe() (string, error) {
	if d.Exe != nil {
		return d.Exe()
	}
	return selfupdate.ExePath()
}

func newDaemonCmd(d Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "daemon",
		Short: "Run the background sync daemon (normally started by systemd)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			return runDaemon(c.Context(), d, cfg, log.New(os.Stderr, "", log.LstdFlags))
		},
	}
}

// recordingClient remembers the hub's latest CLI version from each state
// fetch, so the daemon can self-update without an extra request.
type recordingClient struct {
	*hubclient.Client
	latest string
}

func (r *recordingClient) State(ctx context.Context) (protocol.DesiredState, error) {
	s, err := r.Client.State(ctx)
	if err == nil {
		r.latest = s.LatestCLIVersion
	}
	return s, err
}

func runDaemon(ctx context.Context, d Deps, cfg config.Config, lg *log.Logger) error {
	adapters, err := d.adapters()
	if err != nil {
		return err
	}
	client := hubclient.New(cfg)
	rec := &recordingClient{Client: client}
	lg.Printf("peek daemon started (hub %s, device %s)", cfg.Server, cfg.DeviceName)
	err = daemon.Run(ctx, daemon.Options{
		Events: client.Events,
		Sync: func(ctx context.Context) (daemon.Outcome, error) {
			rec.latest = ""
			rep, err := syncer.Run(ctx, rec, adapters, syncer.Options{})
			return daemon.Outcome{Report: rep, Latest: rec.latest}, err
		},
		Update: func(ctx context.Context, latest string) (bool, error) {
			return guardedUpdate(config.DataDir(), time.Now(), latest, func() (bool, error) {
				return selfupdate.Update(ctx, client, latest)
			})
		},
		Logf: lg.Printf,
	})
	switch {
	case errors.Is(err, daemon.ErrUpdated):
		return nil // exit 0: systemd restarts the new binary
	case errors.Is(err, hubclient.ErrUnauthorized):
		lg.Printf("device was revoked on the hub; exiting (run `peek login` again)")
	}
	return err
}

// postLogin is the default PostLogin hook: first sync, then the daemon
// unless --no-daemon. Neither failing undoes the login.
func postLogin(out io.Writer, d Deps) func(context.Context, login.PostLoginOptions) error {
	first := firstSync(out, d)
	return func(ctx context.Context, o login.PostLoginOptions) error {
		if err := first(ctx, o); err != nil {
			return err
		}
		if !o.NoDaemon {
			installDaemon(ctx, out, d)
		}
		return nil
	}
}

const lingerHint = "To keep the daemon running without an active login session, run: loginctl enable-linger $USER"

func installDaemon(ctx context.Context, out io.Writer, d Deps) {
	ctl := d.daemon()
	bin, err := d.exe()
	if err == nil {
		err = ctl.Install(ctx, bin)
	}
	if err != nil {
		fmt.Fprintf(out, "Could not set up the systemd service: %v\n", err)
		fmt.Fprintln(out, "Keep this machine in sync by running `peek daemon` in the background,")
		fmt.Fprintf(out, "or install the unit file at %s and run `systemctl --user enable --now peek.service`.\n", ctl.UnitPath())
		fmt.Fprintln(out, lingerHint)
		return
	}
	fmt.Fprintf(out, "Installed and started the systemd user service %s.\n", daemon.UnitName)
	keepRunning(ctx, out, d, ctl)
}

// keepRunning makes sure the daemon outlives the login session: it asks when
// it can (Deps.Confirm) and prints the command otherwise.
func keepRunning(ctx context.Context, out io.Writer, d Deps, ctl DaemonCtl) {
	if ctl.Lingering(ctx) {
		return
	}
	if d.Confirm == nil || !d.Confirm(ctx, "Keep syncing while you are logged out of this machine?") {
		fmt.Fprintln(out, lingerHint)
		return
	}
	if err := ctl.EnableLinger(ctx); err != nil {
		fmt.Fprintf(out, "Could not enable it: %v\n", err)
		fmt.Fprintln(out, lingerHint)
		return
	}
	fmt.Fprintln(out, "Done, syncing continues after you log out.")
}

// confirmTTY asks a yes/no question on the terminal, default no. It reads
// /dev/tty because stdin is the script in `curl ... | sh`. Without a
// terminal, or when ctx ends, the answer is no.
func confirmTTY(ctx context.Context, question string) bool {
	if st, err := os.Stdout.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer tty.Close()
	fmt.Fprintf(tty, "%s [y/N] ", question)
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(tty).ReadString('\n')
		answer <- line
	}()
	select {
	case <-ctx.Done():
		fmt.Fprintln(tty)
		return false
	case a := <-answer:
		a = strings.ToLower(strings.TrimSpace(a))
		return a == "y" || a == "yes"
	}
}

// updateRetryAfter is how long a failed or ineffective update to the same
// target version is not retried (avoids a download/restart loop).
const updateRetryAfter = time.Hour

// guardedUpdate runs update unless the same target was already attempted
// within updateRetryAfter. The attempt is recorded in dataDir/update-attempt
// before the update runs.
func guardedUpdate(dataDir string, now time.Time, target string, update func() (bool, error)) (bool, error) {
	path := filepath.Join(dataDir, "update-attempt")
	if b, err := os.ReadFile(path); err == nil {
		if f := strings.Fields(string(b)); len(f) == 2 && f[0] == target {
			var ts int64
			if _, err := fmt.Sscan(f[1], &ts); err == nil && now.Sub(time.Unix(ts, 0)) < updateRetryAfter {
				return false, nil
			}
		}
	}
	if err := os.MkdirAll(dataDir, 0o700); err == nil {
		_ = os.WriteFile(path, []byte(fmt.Sprintf("%s %d\n", target, now.Unix())), 0o600)
	}
	return update()
}
