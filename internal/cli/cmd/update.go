package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/johannSo/ai-head/internal/cli/config"
	"github.com/johannSo/ai-head/internal/cli/hubclient"
	"github.com/johannSo/ai-head/internal/cli/selfupdate"
	"github.com/johannSo/ai-head/internal/version"
)

func newUpdateCmd(Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "update",
		Short: "Update aihead to the version the hub offers",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			client := hubclient.New(cfg)
			state, err := client.State(c.Context())
			if err != nil {
				return fmt.Errorf("fetch desired state: %w", err)
			}
			out := c.OutOrStdout()
			old := version.Version
			updated, err := selfupdate.Update(c.Context(), client, state.LatestCLIVersion)
			if err != nil {
				return err
			}
			if !updated {
				fmt.Fprintf(out, "Already up to date (%s).\n", old)
				return nil
			}
			fmt.Fprintf(out, "Updated aihead %s -> %s.\n", old, state.LatestCLIVersion)
			fmt.Fprintln(out, "A running daemon picks up the new version on its next restart: systemctl --user restart aihead.service")
			return nil
		},
	}
}
