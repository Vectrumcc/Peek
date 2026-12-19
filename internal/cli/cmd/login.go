package cmd

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/johannSo/ai-head/internal/cli/login"
)

func addLoginFlags(c *cobra.Command, o *login.Options) {
	f := c.Flags()
	f.StringVar(&o.Server, "server", "", "hub URL (default: current config)")
	f.StringVar(&o.Name, "name", "", "device name hint shown on the approval screen (default: hostname)")
	f.StringVar(&o.CAFile, "cacert", "", "PEM file with a custom CA for the hub")
	f.BoolVar(&o.NoDaemon, "no-daemon", false, "do not install the background sync daemon")
}

func runLogin(c *cobra.Command, o login.Options, d Deps) error {
	out := c.OutOrStdout()
	post := d.PostLogin
	if post == nil {
		// Placeholder until the sync/daemon tasks wire their hook.
		post = func(context.Context, login.PostLoginOptions) error {
			fmt.Fprintln(out, "Run `aihead sync` to sync.")
			return nil
		}
	}
	return login.Run(c.Context(), o, login.Deps{
		Out:         out,
		Detect:      d.Detect,
		PostLogin:   post,
		OpenBrowser: login.OpenBrowser,
	})
}

func newLoginCmd(d Deps) *cobra.Command {
	var o login.Options
	c := &cobra.Command{
		Use:   "login",
		Short: "Link this machine to an ai-head hub",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return runLogin(c, o, d) },
	}
	addLoginFlags(c, &o)
	return c
}
