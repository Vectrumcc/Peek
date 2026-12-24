package cmd

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/johannSo/Peek/internal/cli/config"
	"github.com/johannSo/Peek/internal/cli/hubclient"
	"github.com/johannSo/Peek/internal/cli/importer"
	"github.com/johannSo/Peek/internal/cli/manifest"
	"github.com/johannSo/Peek/internal/protocol"
)

func newImportCmd(d Deps) *cobra.Command {
	var only string
	var dryRun bool
	c := &cobra.Command{
		Use:   "import",
		Short: "Upload skills and MCP servers found on this machine to the hub",
		Long: "Upload skills and MCP servers that peek does not manage to the hub's library.\n" +
			"Nothing changes locally; assign the imported items to devices in the hub's UI.",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			adapters, err := d.adapters()
			if err != nil {
				return err
			}
			m, err := manifest.Load(config.DataDir())
			if err != nil {
				return err
			}
			res, err := importer.Collect(adapters, m, protocol.Harness(only))
			if err != nil {
				return err
			}
			out := c.OutOrStdout()
			for _, n := range res.Notes {
				fmt.Fprintln(out, "Note:", n)
			}
			if res.Empty() {
				fmt.Fprintln(out, "Nothing to import.")
				return nil
			}
			printImportPlan(out, res.Request, dryRun)
			if dryRun {
				return nil
			}
			ir, err := hubclient.New(cfg).Import(c.Context(), res.Request)
			if err != nil {
				return err
			}
			printImportResult(out, ir)
			return nil
		},
	}
	c.Flags().StringVar(&only, "harness", "", "only import from this harness (claude-code, codex, opencode)")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "list what would be imported without uploading")
	return c
}

func printImportPlan(out io.Writer, r protocol.ImportRequest, dryRun bool) {
	verb := "Importing"
	if dryRun {
		verb = "Would import"
	}
	fmt.Fprintf(out, "%s %d skill(s) and %d MCP server(s):\n", verb, len(r.Skills), len(r.MCPs))
	for _, s := range r.Skills {
		fmt.Fprintf(out, "  skill  %s (%d KiB)\n", s.Name, (len(s.TarGz)+1023)/1024)
	}
	for _, m := range r.MCPs {
		fmt.Fprintf(out, "  mcp    %s (%s)\n", m.Entry.Name, m.Harness)
	}
}

func printImportResult(out io.Writer, r protocol.ImportResult) {
	fmt.Fprintf(out, "Created %d skill(s)", len(r.SkillsCreated))
	if len(r.SkillsCreated) > 0 {
		fmt.Fprintf(out, " (%s)", strings.Join(r.SkillsCreated, ", "))
	}
	fmt.Fprintf(out, " and %d MCP server(s)", len(r.MCPsCreated))
	if len(r.MCPsCreated) > 0 {
		fmt.Fprintf(out, " (%s)", strings.Join(r.MCPsCreated, ", "))
	}
	fmt.Fprintln(out, ".")
	if len(r.Skipped) > 0 {
		fmt.Fprintf(out, "Skipped (already in the hub or invalid): %s\n", strings.Join(r.Skipped, ", "))
	}
	fmt.Fprintln(out, "Assign them to devices in the hub UI. Assigned back to this machine, Peek takes over the copies already here.")
}
