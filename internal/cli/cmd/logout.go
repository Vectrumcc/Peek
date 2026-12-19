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
			if err != nil {
				return err
			}
			if d.PreLogout != nil {
				if err := d.PreLogout(c.Context(), cfg); err != nil {
					return err
				}
			}
			if err := config.Remove(); err != nil {
				return err
			}
			fmt.Fprintf(out, "Removed %s\n", config.Path())
			fmt.Fprintf(out, "Logged out of %s. The device remains listed in the hub until you delete it there.\n", cfg.Server)
			return nil
		},
	}
}
