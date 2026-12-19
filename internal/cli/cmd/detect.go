package cmd

import (
	"github.com/johannSo/ai-head/internal/cli/harness"
	"github.com/johannSo/ai-head/internal/protocol"
)

// detectHarnesses lists the harnesses installed on this machine.
func detectHarnesses() []protocol.Harness {
	var found []protocol.Harness
	for _, a := range harness.All(harness.Default()) {
		if a.Detect() {
			found = append(found, a.ID())
		}
	}
	return found
}
