package k8s

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/MRGHOSJ/afon/pkg/driver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// leasesGVR is the coordination.k8s.io resource the target lock lives
// in: a Lease is the API's purpose-built object for holder + expiry
// with optimistic concurrency, which is exactly the lock contract.
var leasesGVR = schema.GroupVersionResource{Group: "coordination.k8s.io", Version: "v1", Resource: "leases"}

const (
	// lockLeaseName is the single Lease guarding applies to the
	// driver's namespace — one name per namespace, so every flow
	// sharing a namespace serializes (mirroring the fake's per-state-
	// dir lock file).
	lockLeaseName = "afon-lock"
	// lockLeaseDuration (D) is how long a lease survives without
	// renewal. The renew loop refreshes at D/3, so a live holder
	// never ages past D/3, and a dead holder (kill -9 stops the
	// loop) leaves the lease stealable after at most D.
	lockLeaseDuration = 30 * time.Second
	// lockFreshWindow is the age below which a lease's holder is
	// treated as certainly alive: the renewal cadence says it checked
	// in recently, so an acquirer refuses instead of waiting.
	lockFreshWindow = lockLeaseDuration / 3
	// lockOpTimeout bounds lock maintenance calls made outside the
	// caller's context (the renew loop, release teardown).
	lockOpTimeout = 5 * time.Second
	// lockStampLayout is metav1.MicroTime's JSON layout: acquireTime
	// and renewTime are microTimes, and the API server parses them
	// strictly — exactly six fractional digits, which RFC3339Nano's
	// variable precision does not produce (envtest caught the
	// resulting 400s).
	lockStampLayout = "2006-01-02T15:04:05.000000Z07:00"
)

// lockStamp renders a lease timestamp the way metav1.MicroTime
// marshals one: UTC, fixed microsecond precision.
func lockStamp(now time.Time) string {
	return now.UTC().Format(lockStampLayout)
}

var (
	// lockRenewInterval is D/3: two failed renewals still leave margin
	// before expiry. A var so tests can shorten it.
	lockRenewInterval = lockLeaseDuration / 3
	// lockPollInterval is the acquire loop's cadence while waiting a
	// mid-life holder (age in [D/3, D)) out.
	lockPollInterval = time.Second
	// maxRenewFailures consecutive failed renewals end the session:
	// the run can no longer prove it holds the lock. Release surfaces
	// the error; the lease expires on its own schedule.
	maxRenewFailures = 3
)

var _ driver.Locker = (*Driver)(nil)

// Lock implements driver.Locker (see the interface for the contract):
// an exclusive Lease in the driver's namespace whose holder identity
// is the applying flow. A busy lease refuses immediately below D/3,
// is polled through the [D/3, D) tail of its life, and is CAS-stolen
// once expired — Update carries the Get's resourceVersion, so a
// renewal landing between read and write conflicts and the loop
// re-evaluates rather than stealing a live holder.
func (d *Driver) Lock(ctx context.Context, flow string) (driver.LockSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	leases := d.dyn.Resource(leasesGVR).Namespace(d.namespace)
	// Fast path: no lease yet — create it held.
	_, err := leases.Create(ctx, newLockLease(d.namespace, flow, time.Now()), metav1.CreateOptions{})
	switch {
	case err == nil:
		return d.newLeaseSession(flow), nil
	case !apierrors.IsAlreadyExists(err):
		return nil, fmt.Errorf("k8s driver: creating apply lock: %w", err)
	}

	for {
		u, err := leases.Get(ctx, lockLeaseName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			// Released between our Create and this Get — retry the
			// fast path rather than looping on a missing lease.
			_, cerr := leases.Create(ctx, newLockLease(d.namespace, flow, time.Now()), metav1.CreateOptions{})
			switch {
			case cerr == nil:
				return d.newLeaseSession(flow), nil
			case apierrors.IsAlreadyExists(cerr):
				continue
			default:
				return nil, fmt.Errorf("k8s driver: creating apply lock: %w", cerr)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("k8s driver: reading apply lock: %w", err)
		}
		holder := leaseHolder(u)
		age := time.Since(lockAcquiredAt(u))
		switch {
		case age < lockFreshWindow:
			return nil, &driver.ErrLockHeld{Holder: holder}
		case age < lockLeaseDuration:
			// Mid-life: wait one poll tick and re-evaluate — a
			// renewal makes it fresh (refuse), expiry makes it
			// stealable, cancellation ends the wait.
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(lockPollInterval):
			}
			continue
		}
		// Expired (or timestampless): CAS-steal.
		stolen := u.DeepCopy()
		if err := takeLock(stolen, flow, time.Now()); err != nil {
			return nil, fmt.Errorf("k8s driver: taking apply lock: %w", err)
		}
		if _, err := leases.Update(ctx, stolen, metav1.UpdateOptions{}); err == nil {
			return d.newLeaseSession(flow), nil
		} else if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
			continue // renewed or released mid-flight — re-evaluate
		} else {
			return nil, fmt.Errorf("k8s driver: taking apply lock: %w", err)
		}
	}
}

// newLockLease renders a fresh lease held by flow: acquire and renew
// stamps are both now, so the age clock starts at zero.
func newLockLease(namespace, flow string, now time.Time) *unstructured.Unstructured {
	stamp := lockStamp(now)
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "coordination.k8s.io/v1",
		"kind":       "Lease",
		"metadata": map[string]any{
			"name":      lockLeaseName,
			"namespace": namespace,
		},
		"spec": map[string]any{
			"holderIdentity":       flow,
			"leaseDurationSeconds": int64(lockLeaseDuration / time.Second),
			"acquireTime":          stamp,
			"renewTime":            stamp,
		},
	}}
}

// takeLock rewrites u into the caller's hold: new holder identity,
// acquire and renew stamps reset to now.
func takeLock(u *unstructured.Unstructured, flow string, now time.Time) error {
	stamp := lockStamp(now)
	for field, value := range map[string]any{
		"holderIdentity": flow,
		"acquireTime":    stamp,
		"renewTime":      stamp,
	} {
		if err := unstructured.SetNestedField(u.Object, value, "spec", field); err != nil {
			return fmt.Errorf("setting spec.%s: %w", field, err)
		}
	}
	return nil
}

// leaseHolder reads the lease's holder identity, "" when unset.
func leaseHolder(u *unstructured.Unstructured) string {
	s, _, _ := unstructured.NestedString(u.Object, "spec", "holderIdentity")
	return s
}

// lockAcquiredAt reads the lease's last check-in: renewTime, falling
// back to acquireTime. Zero when the lease carries neither (an
// ancient or hand-edited lease) — callers treat that as expired.
func lockAcquiredAt(u *unstructured.Unstructured) time.Time {
	for _, key := range []string{"renewTime", "acquireTime"} {
		s, ok, _ := unstructured.NestedString(u.Object, "spec", key)
		if !ok || s == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// leaseSession is a held apply lock: the Lease whose holder identity
// is our flow, refreshed by a background renew loop at D/3. The loop
// ends early after maxRenewFailures — the run can no longer prove it
// holds the lock — and Release then reports that. Nothing here wedges
// a target: the lease expires D after the last renewal whether or not
// Release ever runs.
type leaseSession struct {
	d    *Driver
	flow string
	stop chan struct{}
	done chan struct{}
	once sync.Once

	mu       sync.Mutex
	renewErr error
	err      error
}

// newLeaseSession starts the renew loop for a lease Lock just acquired
// (created or CAS-stolen).
func (d *Driver) newLeaseSession(flow string) *leaseSession {
	s := &leaseSession{d: d, flow: flow, stop: make(chan struct{}), done: make(chan struct{})}
	go s.renewLoop()
	return s
}

func (s *leaseSession) renewLoop() {
	defer close(s.done)
	failures := 0
	ticker := time.NewTicker(lockRenewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			if err := s.renew(); err != nil {
				failures++
				if failures >= maxRenewFailures {
					s.setRenewErr(fmt.Errorf("apply lock renewal failed %d times: %w", failures, err))
					return
				}
			} else {
				failures = 0
			}
		}
	}
}

// renew checks the lease is still ours and pushes its renewTime
// forward. A holder that is not us (we went quiet, someone stole) or
// a conflicting update counts as a renewal failure — after
// maxRenewFailures the session gives up.
func (s *leaseSession) renew() error {
	ctx, cancel := context.WithTimeout(context.Background(), lockOpTimeout)
	defer cancel()
	leases := s.d.dyn.Resource(leasesGVR).Namespace(s.d.namespace)
	u, err := leases.Get(ctx, lockLeaseName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading lease: %w", err)
	}
	if holder := leaseHolder(u); holder != s.flow {
		return fmt.Errorf("lease held by %q, not this run", holder)
	}
	stamp := lockStamp(time.Now())
	if err := unstructured.SetNestedField(u.Object, stamp, "spec", "renewTime"); err != nil {
		return fmt.Errorf("setting renewTime: %w", err)
	}
	if _, err := leases.Update(ctx, u, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("renewing lease: %w", err)
	}
	return nil
}

// Release stops the renew loop, then deletes the lease — but only
// while it is still ours: read holder and resourceVersion first, so a
// lease another run stole (this one stayed quiet past expiry)
// survives. Idempotent: later calls repeat the first result, and a
// renewal failure detected mid-run is reported in preference to the
// delete outcome — it is the reason the run may have been unguarded.
func (s *leaseSession) Release(ctx context.Context) error {
	s.once.Do(func() {
		close(s.stop)
		<-s.done
		s.err = s.deleteHeld(ctx)
		if re := s.getRenewErr(); re != nil {
			s.err = re
		}
	})
	return s.err
}

// deleteHeld removes a lease this session still owns. NotFound and a
// precondition Conflict (the holder renewed or the object changed
// under us) are both "already someone else's story" — nil either way.
func (s *leaseSession) deleteHeld(ctx context.Context) error {
	leases := s.d.dyn.Resource(leasesGVR).Namespace(s.d.namespace)
	u, err := leases.Get(ctx, lockLeaseName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("k8s driver: reading apply lock for release: %w", err)
	}
	if holder := leaseHolder(u); holder != s.flow {
		return nil
	}
	uid := u.GetUID()
	rv := u.GetResourceVersion()
	err = leases.Delete(ctx, lockLeaseName, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &rv},
	})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("k8s driver: releasing apply lock: %w", err)
	}
	return nil
}

func (s *leaseSession) setRenewErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.renewErr = err
}

func (s *leaseSession) getRenewErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.renewErr
}
