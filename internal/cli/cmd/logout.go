package cmd

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/johannSo/ai-head/internal/cli/config"
)

func newLogoutCmd(d Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Unlink this machine from the hub",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			out := c.OutOrStdout()
			cfg, err := config.Load()
			if errors.Is(err, config.ErrNotLoggedIn) {
				fmt.Fprintln(out, "Not logged in; nothing to do.")
				return nil
			}
			corrupt := err != nil
			if corrupt {
				// A damaged config must not trap the user in a logged-in
				// state: stop the daemon, clean up and remove the file.
				fmt.Fprintf(c.ErrOrStderr(), "Warning: %v; removing it anyway.\n", err)
			}
			pre := d.PreLogout
			if pre == nil {
				pre = uninstallAll(out, d)
			}
			if err := pre(c.Context(), cfg); err != nil {
				return err
			}
			if err := config.Remove(); err != nil {
				return err
			}
			fmt.Fprintf(out, "Removed %s\n", config.Path())
			if corrupt {
				fmt.Fprintln(out, "Logged out. The device remains listed in the hub until you delete it there.")
				return nil
			}
			fmt.Fprintf(out, "Logged out of %s. The device remains listed in the hub until you delete it there.\n", cfg.Server)
			return nil
		},
	}
}
