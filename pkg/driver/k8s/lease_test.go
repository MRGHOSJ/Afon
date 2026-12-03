package k8s

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MRGHOSJ/afon/pkg/driver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	fake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// seedLease plants a lock lease as a previous holder left it, with
// acquire and renew stamps both at at (so lease age == time since at).
func seedLease(t *testing.T, dyn *fake.FakeDynamicClient, holder string, at time.Time) *unstructured.Unstructured {
	t.Helper()
	created, err := dyn.Resource(leasesGVR).Namespace(testNS).
		Create(context.Background(), newLockLease(testNS, holder, at), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("seeding lease: %v", err)
	}
	return created
}

func getLease(t *testing.T, dyn *fake.FakeDynamicClient) (*unstructured.Unstructured, bool) {
	t.Helper()
	u, err := dyn.Resource(leasesGVR).Namespace(testNS).
		Get(context.Background(), lockLeaseName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("reading lease: %v", err)
	}
	return u, true
}

// setStamp rewrites one of the lease's spec timestamps (test helper).
func setStamp(t *testing.T, u *unstructured.Unstructured, field, stamp string) {
	t.Helper()
	if err := unstructured.SetNestedField(u.Object, stamp, "spec", field); err != nil {
		t.Fatalf("setting spec.%s: %v", field, err)
	}
}

// withInterval overrides a cadence var for one test, restoring it at
// cleanup. Call it before the session goroutine starts; cleanup runs
// after any t.Cleanup registered later (so a session release queued
// afterwards stops first).
func withInterval(t *testing.T, p *time.Duration, d time.Duration) {
	t.Helper()
	old := *p
	*p = d
	t.Cleanup(func() { *p = old })
}

func TestLockStealsExpiredLease(t *testing.T) {
	d, dyn := newTestDriver(t, false, nil)
	seedLease(t, dyn, "dead-flow", time.Now().Add(-lockLeaseDuration-time.Minute))
	ctx := context.Background()

	s, err := d.Lock(ctx, "web")
	if err != nil {
		t.Fatalf("Lock over expired lease = %v, want steal", err)
	}
	cur, ok := getLease(t, dyn)
	if !ok {
		t.Fatal("lease vanished after the steal")
	}
	if holder := leaseHolder(cur); holder != "web" {
		t.Errorf("holder = %q, want web", holder)
	}

	// A third contender sees the fresh steal and refuses.
	if _, err := d.Lock(ctx, "rival"); !isLockHeld(err) {
		t.Errorf("rival Lock = %v, want *driver.ErrLockHeld", err)
	}
	if err := s.Release(ctx); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, ok := getLease(t, dyn); ok {
		t.Error("lease still present after Release")
	}
}

func TestLockRefusesFreshLease(t *testing.T) {
	d, dyn := newTestDriver(t, false, nil)
	seedLease(t, dyn, "live-flow", time.Now())

	_, err := d.Lock(context.Background(), "web")
	var held *driver.ErrLockHeld
	if !errors.As(err, &held) {
		t.Fatalf("err = %v, want *driver.ErrLockHeld", err)
	}
	if held.Holder != "live-flow" {
		t.Errorf("holder = %q, want live-flow", held.Holder)
	}
}

// TestLockPollsMidLifeHolderUntilRenewed: a lease in [D/3, D) is
// polled, not stolen — when the holder renews mid-wait, the acquirer
// refuses with that holder's name.
func TestLockPollsMidLifeHolderUntilRenewed(t *testing.T) {
	withInterval(t, &lockPollInterval, 10*time.Millisecond)
	d, dyn := newTestDriver(t, false, nil)
	mid := seedLease(t, dyn, "holder-flow", time.Now().Add(-lockFreshWindow-time.Second))

	renewed := mid.DeepCopy()
	setStamp(t, renewed, "renewTime", time.Now().UTC().Format(time.RFC3339Nano))
	gets := 0
	dyn.PrependReactor("get", "leases", func(action k8stesting.Action) (bool, runtime.Object, error) {
		gets++
		if gets == 2 {
			return true, renewed, nil // the holder renewed while we waited
		}
		return false, nil, nil
	})

	_, err := d.Lock(context.Background(), "web")
	var held *driver.ErrLockHeld
	if !errors.As(err, &held) {
		t.Fatalf("err = %v, want *driver.ErrLockHeld after the holder renewed", err)
	}
	if held.Holder != "holder-flow" {
		t.Errorf("holder = %q, want holder-flow", held.Holder)
	}
	if gets < 2 {
		t.Errorf("lease read %d times, want >= 2 (a mid-life holder must be waited out, not stolen)", gets)
	}
}

// TestLockPollsMidLifeHolderUntilExpiry: a lease in [D/3, D) that
// stops being renewed becomes stealable — the acquirer waits, sees
// expiry, and takes over.
func TestLockPollsMidLifeHolderUntilExpiry(t *testing.T) {
	withInterval(t, &lockPollInterval, 10*time.Millisecond)
	d, dyn := newTestDriver(t, false, nil)
	mid := seedLease(t, dyn, "holder-flow", time.Now().Add(-lockFreshWindow-time.Second))

	expired := mid.DeepCopy()
	setStamp(t, expired, "renewTime", time.Now().Add(-lockLeaseDuration-time.Minute).UTC().Format(time.RFC3339Nano))
	gets := 0
	dyn.PrependReactor("get", "leases", func(action k8stesting.Action) (bool, runtime.Object, error) {
		gets++
		if gets == 2 {
			return true, expired, nil // the holder went quiet past expiry
		}
		return false, nil, nil
	})

	s, err := d.Lock(context.Background(), "web")
	if err != nil {
		t.Fatalf("Lock = %v, want a steal after the wait", err)
	}
	cur, ok := getLease(t, dyn)
	if !ok {
		t.Fatal("lease vanished after the steal")
	}
	if holder := leaseHolder(cur); holder != "web" {
		t.Errorf("holder = %q, want web", holder)
	}
	if err := s.Release(context.Background()); err != nil {
		t.Fatalf("Release: %v", err)
	}
}

// TestLeaseSessionRenewsAndReleases: the session pushes renewTime
// forward on its own, and Release deletes the lease (twice is fine).
func TestLeaseSessionRenewsAndReleases(t *testing.T) {
	withInterval(t, &lockRenewInterval, 10*time.Millisecond)
	d, dyn := newTestDriver(t, false, nil)
	ctx := context.Background()

	s, err := d.Lock(ctx, "web")
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	first, _ := getLease(t, dyn)
	before, _, _ := unstructured.NestedString(first.Object, "spec", "renewTime")

	time.Sleep(60 * time.Millisecond)
	cur, _ := getLease(t, dyn)
	after, _, _ := unstructured.NestedString(cur.Object, "spec", "renewTime")
	if after == before {
		t.Errorf("renewTime never advanced (%s) — renew loop not running", after)
	}

	if err := s.Release(ctx); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, ok := getLease(t, dyn); ok {
		t.Error("lease still present after Release")
	}
	if err := s.Release(ctx); err != nil {
		t.Errorf("second Release = %v, want nil", err)
	}
}

// TestLeaseSessionRenewFailureSurfaces: once another holder takes the
// lease, the renew loop gives up after maxRenewFailures and Release
// reports the failure — without deleting the thief's lease.
func TestLeaseSessionRenewFailureSurfaces(t *testing.T) {
	withInterval(t, &lockRenewInterval, 5*time.Millisecond)
	d, dyn := newTestDriver(t, false, nil)
	ctx := context.Background()

	s, err := d.Lock(ctx, "web")
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}

	// A thief takes over (this session was quiet long enough).
	stolen, _ := getLease(t, dyn)
	if err := takeLock(stolen, "thief", time.Now()); err != nil {
		t.Fatalf("takeLock: %v", err)
	}
	if _, err := dyn.Resource(leasesGVR).Namespace(testNS).
		Update(ctx, stolen, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("stealing update: %v", err)
	}

	// Enough ticks for maxRenewFailures consecutive failures.
	time.Sleep(100 * time.Millisecond)

	err = s.Release(ctx)
	if err == nil {
		t.Fatal("Release = nil, want the renewal failure surfaced")
	}
	if !strings.Contains(err.Error(), "renewal failed") {
		t.Errorf("Release err = %v, want it to name the renewal failure", err)
	}
	if cur, ok := getLease(t, dyn); !ok || leaseHolder(cur) != "thief" {
		t.Errorf("thief lease missing or altered: ok=%v holder=%q", ok, leaseHolder(cur))
	}
}

func TestLockHonoursCancelledContext(t *testing.T) {
	d, _ := newTestDriver(t, false, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := d.Lock(ctx, "web"); !errors.Is(err, context.Canceled) {
		t.Errorf("Lock with cancelled ctx = %v, want context.Canceled", err)
	}
}

// isLockHeld reports whether err is the concurrency refusal.
func isLockHeld(err error) bool {
	var held *driver.ErrLockHeld
	return errors.As(err, &held)
}
