package engine

import (
	"strings"
	"testing"

	"github.com/MRGHOSJ/afon/pkg/driver"
)

// TestPlanDesiredObjects: checks receive every object the plan keeps
// or creates — single-diff and multi-object entries alike — and never
// an OpDelete object (something only a delete removes is not
// something apply must patch).
func TestPlanDesiredObjects(t *testing.T) {
	p := &Plan{
		Flow: "t",
		Entries: []PlanEntry{
			{NodeID: "one", Kind: KindResource, Status: PlanCreate,
				Diff: &driver.Diff{Op: driver.OpCreate,
					Object: driver.Object{Kind: "ConfigMap", Name: "keep"}}},
			{NodeID: "gone", Kind: KindResource, Status: PlanDelete,
				Diff: &driver.Diff{Op: driver.OpDelete,
					Object: driver.Object{Kind: "ConfigMap", Name: "dead"}}},
			{NodeID: "batch", Kind: KindResource, Status: PlanDelete,
				Diffs: []driver.Diff{
					{Op: driver.OpCreate, Object: driver.Object{Kind: "Service", Name: "new"}},
					{Op: driver.OpNone, Object: driver.Object{Kind: "Service", Name: "same"}},
					{Op: driver.OpDelete, Object: driver.Object{Kind: "Service", Name: "old"}},
				}},
			{NodeID: "action", Kind: KindAction, Status: PlanCached},
		},
		Summary: map[string]int{},
	}
	got := p.DesiredObjects()
	want := []string{"ConfigMap/keep", "Service/new", "Service/same"}
	if len(got) != len(want) {
		t.Fatalf("objects = %v, want %v", got, want)
	}
	for i, o := range got {
		if o.Name != strings.Split(want[i], "/")[1] {
			t.Errorf("object[%d] = %s, want %s", i, o.Name, want[i])
		}
	}
}

// TestRenderText_Warnings: warnings render after the summary as
// `  warning:` lines, and a warning-free plan never grows the block.
func TestRenderText_Warnings(t *testing.T) {
	p := renderTextFixture()
	if strings.Contains(p.RenderText(), "warning:") {
		t.Fatalf("warning-free plan must not render warnings:\n%s", p.RenderText())
	}
	p.Warnings = []string{"access: patch denied for configmaps", "networking: no IngressClass"}
	out := p.RenderText()
	idxSummary := strings.Index(out, "summary: ")
	idxWarn := strings.Index(out, "\nwarnings:\n")
	if idxSummary < 0 || idxWarn < 0 || idxWarn < idxSummary {
		t.Fatalf("warnings must follow the summary:\n%s", out)
	}
	if !strings.Contains(out, "  warning: access: patch denied for configmaps") ||
		!strings.Contains(out, "  warning: networking: no IngressClass") {
		t.Fatalf("warnings block missing lines:\n%s", out)
	}
}
