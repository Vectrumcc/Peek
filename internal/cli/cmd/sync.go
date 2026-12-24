package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/johannSo/Peek/internal/cli/config"
	"github.com/johannSo/Peek/internal/cli/harness"
	"github.com/johannSo/Peek/internal/cli/hubclient"
	"github.com/johannSo/Peek/internal/cli/login"
	"github.com/johannSo/Peek/internal/cli/syncer"
	"github.com/johannSo/Peek/internal/protocol"
)

func newSyncCmd(d Deps) *cobra.Command {
	var dryRun, verbose bool
	c := &cobra.Command{
		Use:   "sync",
		Short: "Apply the hub's skills, MCP servers and AI proxy settings now",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			return runSync(c.Context(), c.OutOrStdout(), d, cfg, dryRun, verbose)
		},
	}
	c.Flags().BoolVar(&dryRun, "dry-run", false, "show what would change without writing anything")
	c.Flags().BoolVarP(&verbose, "verbose", "v", false, "also list unchanged items")
	return c
}

// adapters returns the harness adapters for this machine.
func (d Deps) adapters() ([]harness.Adapter, error) {
	if d.Adapters != nil {
		return d.Adapters()
	}
	return defaultAdapters()
}

func defaultAdapters() ([]harness.Adapter, error) {
	env, err := harness.Default()
	if err != nil {
		return nil, err
	}
	return harness.All(env), nil
}

func runSync(ctx context.Context, out io.Writer, d Deps, cfg config.Config, dryRun, verbose bool) error {
	adapters, err := d.adapters()
	if err != nil {
		return err
	}
	rep, err := syncer.Run(ctx, hubclient.New(cfg), adapters, syncer.Options{DryRun: dryRun})
	if err != nil && rep.Revision == "" && len(rep.Results) == 0 {
		return err // nothing was applied
	}
	printResults(out, rep.Results, verbose)
	sum := summarize(rep.Results)
	conflicts := syncer.Conflicts(rep.Results)
	switch {
	case err == nil && len(rep.Results) == 0:
		fmt.Fprintln(out, "Nothing is assigned to this device yet. Choose what it gets:")
		fmt.Fprintf(out, "  %s\n", deviceURL(cfg))
	case dryRun && sum == "":
		fmt.Fprintln(out, "Dry run: nothing to change.")
	case dryRun:
		fmt.Fprintf(out, "Dry run: %s (nothing written).\n", sum)
	case sum == "":
		fmt.Fprintln(out, "Everything up to date.")
	default:
		fmt.Fprintf(out, "Synced: %s.\n", sum)
	}
	if conflicts > 0 {
		fmt.Fprintf(out, "%s not applied: this machine has its own version of the items marked \"conflict\". Peek left them alone.\n", plural(conflicts, "item"))
	}
	if err != nil {
		return err
	}
	if !rep.OK {
		return errors.New("sync finished with errors")
	}
	return nil
}

// deviceURL is this device's page in the hub's UI.
func deviceURL(cfg config.Config) string {
	return strings.TrimRight(cfg.Server, "/") + "/devices/" + cfg.DeviceID
}

func plural(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}

// printResults prints a table of the results; unchanged rows only when
// verbose.
func printResults(out io.Writer, results []protocol.ItemResult, verbose bool) {
	var rows []protocol.ItemResult
	for _, r := range results {
		if verbose || r.Action != syncer.ActionUnchanged {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HARNESS\tKIND\tNAME\tACTION\tMESSAGE")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Harness, r.Kind, r.Name, r.Action, oneLine(r.Message))
	}
	tw.Flush()
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

var summaryOrder = []string{
	syncer.ActionInstalled, syncer.ActionUpdated, syncer.ActionAdopted, syncer.ActionRemoved,
	syncer.ActionSkipped, syncer.ActionConflict, syncer.ActionError,
}

// summarize counts the non-unchanged results by action, e.g.
// "2 installed, 1 conflict"; "" when nothing changes.
func summarize(results []protocol.ItemResult) string {
	counts := map[string]int{}
	for _, r := range results {
		counts[r.Action]++
	}
	var parts []string
	for _, a := range summaryOrder {
		n := counts[a]
		switch {
		case n == 0:
		case a == syncer.ActionConflict || a == syncer.ActionError:
			parts = append(parts, plural(n, a))
		default:
			parts = append(parts, fmt.Sprintf("%d %s", n, a))
		}
	}
	return strings.Join(parts, ", ")
}

// firstSync is the default PostLogin hook: sync right away and print the
// results. A failure does not undo the login.
func firstSync(out io.Writer, d Deps) func(context.Context, login.PostLoginOptions) error {
	return func(ctx context.Context, o login.PostLoginOptions) error {
		fmt.Fprintln(out, "Running first sync...")
		if err := runSync(ctx, out, d, o.Config, false, false); err != nil {
			fmt.Fprintf(out, "First sync failed: %v\nRun `peek sync` to retry.\n", err)
		}
		return nil
	}
}

// uninstallAll is the default PreLogout hook: remove everything peek
// installed and forget the manifest and skill cache.
func uninstallAll(out io.Writer, d Deps) func(context.Context, config.Config) error {
	return func(ctx context.Context, _ config.Config) error {
		// Stop the daemon first so it cannot re-sync while we remove things.
		if err := d.daemon().Uninstall(ctx); err != nil {
			return fmt.Errorf("stop the daemon: %w", err)
		}
		adapters, err := d.adapters()
		if err != nil {
			return err
		}
		results, err := syncer.Uninstall(ctx, adapters, syncer.Options{})
		printResults(out, results, false)
		if n := len(results); n > 0 {
			fmt.Fprintf(out, "Removed managed items: %s.\n", summarize(results))
		}
		if syncer.HasErrors(results) {
			fmt.Fprintln(out, "Some items could not be removed and were left in place.")
		}
		return err
	}
}

// pending runs a dry-run sync for `peek status`. Conflicts are listed apart:
// they wait for the user, not for the next sync.
func pending(ctx context.Context, d Deps, cfg config.Config) string {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	adapters, err := d.adapters()
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	rep, err := syncer.Run(ctx, hubclient.New(cfg), adapters, syncer.Options{DryRun: true})
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	todo := slices.DeleteFunc(slices.Clone(rep.Results), func(r protocol.ItemResult) bool { return r.Action == syncer.ActionConflict })
	s := summarize(todo)
	if s == "" {
		s = "none"
	}
	if n := syncer.Conflicts(rep.Results); n > 0 {
		s += fmt.Sprintf("\nConflicts:  %d (run `peek sync` for details)", n)
	}
	return s
}
