package engine

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/MRGHOSJ/afon/pkg/driver"
	"github.com/MRGHOSJ/afon/pkg/driver/fake"
	"github.com/MRGHOSJ/afon/pkg/release"
)

// targetFlow has one resource node — the minimal flow that writes
// objects, a release record, and inventory for a target.
const targetFlow = `apiVersion: afon.dev/flow/v1
kind: Flow
metadata: {name: tgt}
spec:
  nodes:
    - id: r1
      type: res1
      config: {}
`

// readerFake adds the ObjectReader capability to the fake driver so a
// record can capture inventory: each instance reports its own UID, so
// a test can prove which target's live state a record read.
type readerFake struct {
	*fake.Driver
	uid string
}

func (r *readerFake) Read(ctx context.Context, owner driver.Owner, objs []driver.Object) ([]driver.LiveObject, error) {
	live := map[string]driver.Object{}
	for _, o := range r.Driver.Objects() {
		live[o.Key()] = o
	}
	var out []driver.LiveObject
	for _, want := range objs {
		l, ok := live[want.Key()]
		if !ok {
			continue // absent from live state is data, not an error
		}
		out = append(out, driver.LiveObject{Object: l, UID: r.uid, Hash: "hash-" + r.uid})
	}
	return out, nil
}

// TestApplyTwoFakeTargetsIsolated: one flow applied to two named
// targets with separate fake state — each driver receives only its
// own writes, and each release record attributes its target and its
// inventory to the driver that produced them.
func TestApplyTwoFakeTargetsIsolated(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register(&resNodeType{name: "res1", objs: []driver.Object{waitObj("a")}}); err != nil {
		t.Fatal(err)
	}
	flow, err := compileWith(t, targetFlow, reg)
	if err != nil {
		t.Fatal(err)
	}

	alpha := &readerFake{Driver: fake.New(), uid: "uid-alpha"}
	beta := &readerFake{Driver: fake.New(), uid: "uid-beta"}
	backend := &memBackend{}
	ctx := context.Background()
	store := NewMemoryStore()

	applyTo := func(name string, d driver.Driver) (*RunResult, error) {
		return Apply(ctx, flow, store, []Target{{Name: name, Driver: d}},
			ExecutorOptions{Backend: backend})
	}

	if _, err := applyTo("alpha", alpha); err != nil {
		t.Fatalf("apply alpha: %v", err)
	}
	if got := alpha.Objects(); len(got) != 1 {
		t.Errorf("alpha driver objects = %d, want 1", len(got))
	}
	if got := beta.Objects(); len(got) != 0 {
		t.Errorf("beta driver polluted before its own apply: %v", got)
	}

	if _, err := applyTo("beta", beta); err != nil {
		t.Fatalf("apply beta: %v", err)
	}
	if got := beta.Objects(); len(got) != 1 {
		t.Errorf("beta driver objects = %d, want 1", len(got))
	}
	if got := alpha.Objects(); len(got) != 1 {
		t.Errorf("alpha driver changed by beta's apply: %v", got)
	}

	promoted := backend.promoted
	if len(promoted) != 2 {
		t.Fatalf("promoted records = %d, want 2", len(promoted))
	}
	v1, v2 := promoted[0], promoted[1]
	if !reflect.DeepEqual(v1.Targets, []string{"alpha"}) {
		t.Errorf("v1 targets = %v, want [alpha]", v1.Targets)
	}
	if !reflect.DeepEqual(v2.Targets, []string{"beta"}) {
		t.Errorf("v2 targets = %v, want [beta]", v2.Targets)
	}
	checkInventory := func(rec release.Record, target, uid string) {
		t.Helper()
		if len(rec.Inventory) == 0 {
			t.Fatalf("v%d inventory empty (readerFake provides live reads)", rec.Sequence)
		}
		for _, inv := range rec.Inventory {
			if inv.Target != target {
				t.Errorf("v%d inventory %s/%s target = %q, want %q",
					rec.Sequence, inv.Kind, inv.Name, inv.Target, target)
			}
			if inv.UID != uid {
				t.Errorf("v%d inventory %s/%s uid = %q, want %q (read from the wrong driver?)",
					rec.Sequence, inv.Kind, inv.Name, inv.UID, uid)
			}
		}
	}
	checkInventory(v1, "alpha", "uid-alpha")
	checkInventory(v2, "beta", "uid-beta")
}

// TestSingleTargetGuard: plan and apply refuse zero or multiple
// targets at the seam, before any record or object is touched (nil
// flow and store would panic if the guard ran later).
func TestSingleTargetGuard(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		run  func() error
		want string
	}{
		{"apply_no_target", func() error {
			_, err := Apply(ctx, nil, nil, nil, ExecutorOptions{})
			return err
		}, "no target"},
		{"apply_two_targets", func() error {
			_, err := Apply(ctx, nil, nil, []Target{{}, {}}, ExecutorOptions{})
			return err
		}, "multi-target"},
		{"plan_no_target", func() error {
			_, err := BuildPlanOpts(ctx, nil, nil, nil, PlanOptions{})
			return err
		}, "no target"},
		{"plan_two_targets", func() error {
			_, err := BuildPlanOpts(ctx, nil, nil, []Target{{}, {}}, PlanOptions{})
			return err
		}, "multi-target"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}
