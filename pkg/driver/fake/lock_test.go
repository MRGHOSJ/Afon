package fake

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/MRGHOSJ/afon/pkg/driver"
)

// sharedDrivers returns two Driver instances rooted at one state file —
// the shape two concurrent afon processes have.
func sharedDrivers(t *testing.T) (*Driver, *Driver) {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".afon", "fake-state.json")
	a, err := NewPersistent(path)
	if err != nil {
		t.Fatalf("first driver: %v", err)
	}
	b, err := NewPersistent(path)
	if err != nil {
		t.Fatalf("second driver: %v", err)
	}
	return a, b
}

func TestLockRefusesSecondHolder(t *testing.T) {
	a, b := sharedDrivers(t)
	ctx := context.Background()

	held, err := a.Lock(ctx, "flow-a")
	if err != nil {
		t.Fatalf("first Lock: %v", err)
	}

	_, err = b.Lock(ctx, "flow-b")
	var lockHeld *driver.ErrLockHeld
	if !errors.As(err, &lockHeld) {
		t.Fatalf("second Lock = %v, want *driver.ErrLockHeld", err)
	}

	if err := held.Release(ctx); err != nil {
		t.Fatalf("Release: %v", err)
	}

	next, err := b.Lock(ctx, "flow-b")
	if err != nil {
		t.Fatalf("Lock after Release: %v", err)
	}
	if err := next.Release(ctx); err != nil {
		t.Fatalf("second Lock Release: %v", err)
	}
}

func TestLockReleaseIdempotent(t *testing.T) {
	a, _ := sharedDrivers(t)
	ctx := context.Background()

	s, err := a.Lock(ctx, "flow")
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	if err := s.Release(ctx); err != nil {
		t.Fatalf("first Release: %v", err)
	}
	if err := s.Release(ctx); err != nil {
		t.Fatalf("second Release = %v, want nil", err)
	}
}

func TestLockIsolatedStateDirs(t *testing.T) {
	ctx := context.Background()
	a, err := NewPersistent(filepath.Join(t.TempDir(), "a", "fake-state.json"))
	if err != nil {
		t.Fatalf("driver a: %v", err)
	}
	b, err := NewPersistent(filepath.Join(t.TempDir(), "b", "fake-state.json"))
	if err != nil {
		t.Fatalf("driver b: %v", err)
	}

	sa, err := a.Lock(ctx, "flow-a")
	if err != nil {
		t.Fatalf("Lock a: %v", err)
	}
	sb, err := b.Lock(ctx, "flow-b")
	if err != nil {
		t.Fatalf("Lock b = %v, want nil (separate state dirs must not contend)", err)
	}
	if err := sa.Release(ctx); err != nil {
		t.Fatalf("Release a: %v", err)
	}
	if err := sb.Release(ctx); err != nil {
		t.Fatalf("Release b: %v", err)
	}
}

func TestLockInMemoryIsNoop(t *testing.T) {
	d := New()
	ctx := context.Background()

	// No file to lock: every call acquires, releases stay nil.
	s1, err := d.Lock(ctx, "flow-a")
	if err != nil {
		t.Fatalf("first Lock: %v", err)
	}
	s2, err := d.Lock(ctx, "flow-b")
	if err != nil {
		t.Fatalf("second Lock = %v, want nil (in-memory drivers coordinate nothing)", err)
	}
	if err := s1.Release(ctx); err != nil {
		t.Fatalf("Release 1: %v", err)
	}
	if err := s2.Release(ctx); err != nil {
		t.Fatalf("Release 2: %v", err)
	}
}

func TestLockHonoursCancelledContext(t *testing.T) {
	a, _ := sharedDrivers(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := a.Lock(ctx, "flow"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Lock with cancelled ctx = %v, want context.Canceled", err)
	}
}
