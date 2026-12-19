// Package cmd wires the aihead cobra commands.
package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/johannSo/ai-head/internal/cli/config"
	"github.com/johannSo/ai-head/internal/cli/login"
	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/version"
)

// Deps are the replaceable collaborators of the commands; later tasks fill
// the hooks in (sync, daemon, adapters).
type Deps struct {
	Detect    func() []protocol.Harness
	PostLogin func(ctx context.Context, o login.PostLoginOptions) error
	PreLogout func(ctx context.Context, c config.Config) error
}

// DefaultDeps returns the production wiring.
func DefaultDeps() Deps {
	return Deps{
		Detect: detectHarnesses,
		PostLogin: func(ctx context.Context, o login.PostLoginOptions) error {
			fmt.Println("Run `aihead sync` to sync.")
			return nil
		},
	}
}

// NewRoot builds the command tree.
func NewRoot(d Deps) *cobra.Command {
	var loginAlias bool
	var lo login.Options
	root := &cobra.Command{
		Use:           "aihead",
		Short:         "Sync skills, MCP servers and AI proxy settings from your ai-head hub",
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
	root.PersistentFlags().BoolVar(&loginAlias, "login", false, "alias for `aihead login`")
	addLoginFlags(root, &lo)
	root.AddCommand(newLoginCmd(d), newLogoutCmd(d), newStatusCmd(d), newVersionCmd())
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the aihead version",
		Args:  cobra.NoArgs,
		Run:   func(c *cobra.Command, _ []string) { fmt.Fprintln(c.OutOrStdout(), version.Version) },
	}
}

// Execute runs the CLI and returns the process exit code.
func Execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := NewRoot(DefaultDeps()).ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "aihead:", err)
		return 1
	}
	return 0
}
