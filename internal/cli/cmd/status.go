package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/johannSo/ai-head/internal/cli/config"
)

func newStatusCmd(d Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show login and sync status",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			out := c.OutOrStdout()
			fmt.Fprintf(out, "Server:     %s\n", cfg.Server)
			fmt.Fprintf(out, "Device:     %s (%s)\n", cfg.DeviceName, cfg.DeviceID)
			var hs []string
			if d.Detect != nil {
				for _, h := range d.Detect() {
					hs = append(hs, string(h))
				}
			}
			if len(hs) == 0 {
				hs = []string{"none"}
			}
			fmt.Fprintf(out, "Harnesses:  %s\n", strings.Join(hs, ", "))
			fmt.Fprintf(out, "Last sync:  %s\n", lastSync())
			fmt.Fprintf(out, "Pending:    %s\n", pending(c.Context(), d, cfg))
			return nil
		},
	}
}

// lastSync reads the optional "lastSync" (RFC 3339) field of the manifest.
func lastSync() string {
	b, err := os.ReadFile(filepath.Join(config.DataDir(), "manifest.json"))
	if err != nil {
		return "never"
	}
	var m struct {
		LastSync string `json:"lastSync"`
	}
	if json.Unmarshal(b, &m) != nil || m.LastSync == "" {
		return "never"
	}
	if t, err := time.Parse(time.RFC3339, m.LastSync); err == nil {
		return t.Local().Format("2006-01-02 15:04:05")
	}
	return m.LastSync
}
