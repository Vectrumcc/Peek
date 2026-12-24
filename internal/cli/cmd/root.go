// Package cmd wires the peek cobra commands.
package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/johannSo/Peek/internal/cli/config"
	"github.com/johannSo/Peek/internal/cli/harness"
	"github.com/johannSo/Peek/internal/cli/hubclient"
	"github.com/johannSo/Peek/internal/cli/login"
	"github.com/johannSo/Peek/internal/protocol"
	"github.com/johannSo/Peek/internal/version"
)

// Deps are the replaceable collaborators of the commands. Nil hooks get
// the default behaviour: PostLogin runs a first sync, PreLogout removes
// everything peek installed, Adapters uses the real machine.
type Deps struct {
	Detect    func() []protocol.Harness
	PostLogin func(ctx context.Context, o login.PostLoginOptions) error
	PreLogout func(ctx context.Context, c config.Config) error
	Adapters  func() ([]harness.Adapter, error)
	// Daemon manages the systemd user unit; nil uses the real systemd.
	Daemon DaemonCtl
	// Exe returns the path of the peek binary to run as the daemon; nil
	// uses the running executable.
	Exe func() (string, error)
	// Confirm asks the user a yes/no question; nil never asks.
	Confirm func(ctx context.Context, question string) bool
}

// DefaultDeps returns the production wiring.
func DefaultDeps() Deps {
	return Deps{
		Detect:   detectHarnesses,
		Adapters: defaultAdapters,
		Confirm:  confirmTTY,
	}
}

// NewRoot builds the command tree.
func NewRoot(d Deps) *cobra.Command {
	var loginAlias bool
	var lo login.Options
	root := &cobra.Command{
		Use:           "peek",
		Short:         "Sync skills, MCP servers and AI proxy settings from your Peek hub",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if loginAlias {
				return runLogin(c, lo, d)
			}
			return c.Help()
		},
	}
	root.PersistentFlags().BoolVar(&loginAlias, "login", false, "alias for `peek login`")
	addLoginFlags(root, &lo)
	root.AddCommand(newLoginCmd(d), newLogoutCmd(d), newStatusCmd(d), newSyncCmd(d), newDaemonCmd(d), newUpdateCmd(d), newImportCmd(d), newVersionCmd())
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the peek version",
		Args:  cobra.NoArgs,
		Run:   func(c *cobra.Command, _ []string) { fmt.Fprintln(c.OutOrStdout(), version.Version) },
	}
}

// Execute runs the CLI and returns the process exit code.
func Execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := NewRoot(DefaultDeps()).ExecuteContext(ctx)
	return exitCode(os.Stderr, err)
}

// ExitRevoked is the exit code when the hub rejected the device token. The
// systemd unit lists it in RestartPreventExitStatus.
const ExitRevoked = 3

// exitCode reports err on w and maps it to a process exit code.
func exitCode(w io.Writer, err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, hubclient.ErrUnauthorized):
		fmt.Fprintln(w, "peek: device was revoked on the hub; run `peek login` again")
		return ExitRevoked
	default:
		fmt.Fprintln(w, "peek:", err)
		return 1
	}
}
