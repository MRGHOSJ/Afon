package engine

import (
	"fmt"

	"github.com/MRGHOSJ/afon/pkg/driver"
)

// Target binds one named cluster connection to an engine run. Name
// attributes release records (Record.Targets) and inventory
// (InventoryObject.Target) to the target they came from — "" leaves
// both fields absent, which is what plan-only and unnamed internal
// runs do. Driver executes the flow's resource calls; Context names
// the kubeconfig context the connection was resolved from ("" for
// the fake driver).
//
// The engine API takes []Target rather than one Target as the seam
// for a future multi-target run. Today every entry point requires
// exactly one (singleTarget): plan shows one cluster's diff, one
// apply writes one record.
type Target struct {
	Name    string
	Driver  driver.Driver
	Context string
}

// singleTarget enforces the one-target-per-run boundary at the seam.
// Callers guard before any record or object is touched, so a bad
// call fails loudly instead of half-applying.
func singleTarget(targets []Target) (Target, error) {
	switch {
	case len(targets) == 0:
		return Target{}, fmt.Errorf("engine: no target given (exactly one target per run)")
	case len(targets) > 1:
		return Target{}, fmt.Errorf("engine: %d targets given, multi-target runs are not supported (exactly one target per run)",
			len(targets))
	}
	return targets[0], nil
}

// targetNames lifts target names for record attribution. Empty names
// are skipped so unnamed runs leave Record.Targets absent (omitempty
// back-compat with records written before targets existed).
func targetNames(targets []Target) []string {
	var out []string
	for _, t := range targets {
		if t.Name != "" {
			out = append(out, t.Name)
		}
	}
	return out
}
