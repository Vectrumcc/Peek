package cmd

import (
	"github.com/johannSo/ai-head/internal/cli/harness"
	"github.com/johannSo/ai-head/internal/protocol"
)

// detectHarnesses lists the harnesses installed on this machine. Without a
// known home directory nothing can be detected (or safely written), so it
// reports none.
func detectHarnesses() []protocol.Harness {
	env, err := harness.Default()
	if err != nil {
		return nil
	}
	var found []protocol.Harness
	for _, a := range harness.All(env) {
		if a.Detect() {
			found = append(found, a.ID())
		}
	}
	return found
}
