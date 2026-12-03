package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/MRGHOSJ/afon/pkg/driver"
	"github.com/MRGHOSJ/afon/pkg/driver/fake"
)

// lockFixture compiles targetFlow against a persistent fake driver
// rooted at a temp state file — the shape a real afon process has,
// with a file the driver's Locker can contend on.
func lockFixture(t *testing.T) (*CompiledFlow, *fake.Driver) {
	t.Helper()
	reg := NewRegistry()
	if err := reg.Register(&resNodeType{name: "res1", objs: []driver.Object{waitObj("a")}}); err != nil {
		t.Fatal(err)
	}
	flow, err := compileWith(t, targetFlow, reg)
	if err != nil {
		t.Fatal(err)
	}
	d, err := fake.NewPersistent(filepath.Join(t.TempDir(), ".afon", "fake-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	return flow, d
}

// TestApplyRefusesWhenTargetLocked: a held target lock fails Apply
// before any node runs and before Start reserves a record — the
// losing run leaves no history row. After the holder releases, the
// same apply succeeds, and its own lock is free again afterwards
// (Apply releases it after finalize).
func TestApplyRefusesWhenTargetLocked(t *testing.T) {
	ctx := context.Background()
	flow, d := lockFixture(t)
	backend := &memBackend{}

	held, err := d.Lock(ctx, "other-run")
	if err != nil {
		t.Fatalf("seeding held lock: %v", err)
	}

	res, err := Apply(ctx, flow, NewMemoryStore(), []Target{{Name: "ctx", Driver: d}},
		ExecutorOptions{Backend: backend})
	var lockHeld *driver.ErrLockHeld
	if !errors.As(err, &lockHeld) {
		t.Fatalf("err = %v, want *driver.ErrLockHeld", err)
	}
	if res == nil {
		t.Fatal("Apply returned no result alongside the refusal")
	}
	if nodes := res.Snapshot(); len(nodes) != 0 {
		t.Errorf("refused apply ran %d nodes, want 0", len(nodes))
	}
	if startCalls, _, started, _ := backend.counts(); startCalls != 0 || started != 0 {
		t.Errorf("startCalls/started = %d/%d, want 0/0 (no history row for the loser)",
			startCalls, started)
	}
	if got := d.Objects(); len(got) != 0 {
		t.Errorf("refused apply wrote %d objects, want 0", len(got))
	}

	if err := held.Release(ctx); err != nil {
		t.Fatalf("holder Release: %v", err)
	}
	if _, err := Apply(ctx, flow, NewMemoryStore(), []Target{{Name: "ctx", Driver: d}},
		ExecutorOptions{Backend: backend}); err != nil {
		t.Fatalf("Apply after release: %v", err)
	}
	if next, err := d.Lock(ctx, "next"); err != nil {
		t.Fatalf("lock after Apply = %v, want free (Apply must release)", err)
	} else {
		next.Release(ctx)
	}
}

// planFailDriver fails every Plan — a run that errors while holding
// the lock, to prove the release defer still runs.
type planFailDriver struct{ *fake.Driver }

func (d *planFailDriver) Plan(ctx context.Context, owner driver.Owner, desired []driver.Object) ([]driver.Diff, error) {
	return nil, errors.New("plan boom")
}

// TestApplyReleasesLockOnFailure: a run that fails still releases its
// lock (the deferred path runs on every exit), so the next apply is
// not locked out by the dead run.
func TestApplyReleasesLockOnFailure(t *testing.T) {
	ctx := context.Background()
	flow, d := lockFixture(t)

	res, err := Apply(ctx, flow, NewMemoryStore(), []Target{{Name: "ctx", Driver: &planFailDriver{Driver: d}}},
		ExecutorOptions{Backend: &memBackend{}})
	if err == nil {
		t.Fatal("Apply = nil error, want the node failure")
	}
	if res == nil || !res.Failed {
		t.Fatalf("res = %+v, want a failed run", res)
	}

	next, err := d.Lock(ctx, "next")
	if err != nil {
		t.Fatalf("lock after failed Apply = %v, want free (release must run on failure too)", err)
	}
	if err := next.Release(ctx); err != nil {
		t.Fatalf("Release: %v", err)
	}
}
