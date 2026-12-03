package k8s

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/MRGHOSJ/afon/pkg/driver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// TestLeaseEnvtest drives the Lease lock against a real API server
// (kube-apiserver + etcd under envtest): the semantics a fake client
// cannot model — resourceVersion CAS conflicts, server-side
// normalization of the lock's timestamps, delete preconditions — plus
// true two-winner contention. CI pins the assets; locally:
//
//	go install sigs.k8s.io/controller-runtime/tools/setup-envtest@latest
//	$env:KUBEBUILDER_ASSETS = & setup-envtest use 1.37.0 -p path
//	go test -run TestLeaseEnvtest -v ./pkg/driver/k8s/
//
// Without KUBEBUILDER_ASSETS the test skips, matching the spike's
// gated-cluster style.
func TestLeaseEnvtest(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS unset: install envtest assets (setup-envtest use 1.37.0 -p path)")
	}

	env := &envtest.Environment{}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("starting envtest control plane: %v", err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("stopping envtest: %v", err)
		}
	})
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("dynamic client: %v", err)
	}
	ctx := context.Background()

	ns := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Namespace",
		"metadata": map[string]any{"name": testNS},
	}}
	if _, err := dyn.Resource(nsGVR).Create(ctx, ns, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating namespace: %v", err)
	}
	d, err := New(dyn, testMapper(), testNS, false, true)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	leases := dyn.Resource(leasesGVR).Namespace(testNS)

	t.Run("contended lock yields one winner", func(t *testing.T) {
		type outcome struct {
			session driver.LockSession
			err     error
		}
		out := make(chan outcome, 2)
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s, err := d.Lock(ctx, testFlow)
				out <- outcome{s, err}
			}()
		}
		wg.Wait()
		close(out)

		var winner driver.LockSession
		lost := 0
		for o := range out {
			if o.err == nil {
				winner = o.session
				continue
			}
			var held *driver.ErrLockHeld
			if !errors.As(o.err, &held) {
				t.Fatalf("loser error = %v, want ErrLockHeld", o.err)
			}
			if held.Holder != testFlow {
				t.Errorf("ErrLockHeld.Holder = %q, want %q", held.Holder, testFlow)
			}
			lost++
		}
		if winner == nil || lost != 1 {
			t.Fatalf("got winner=%v loser=%d, want exactly one of each", winner != nil, lost)
		}
		t.Cleanup(func() { winner.Release(ctx) })

		if err := winner.Release(ctx); err != nil {
			t.Errorf("Release: %v", err)
		}
		if _, err := leases.Get(ctx, lockLeaseName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Errorf("lease must be gone after Release, Get err = %v", err)
		}
	})

	t.Run("expired lease is stolen with fresh stamps", func(t *testing.T) {
		seeded, err := leases.Create(ctx,
			newLockLease(testNS, "dead-flow", time.Now().Add(-lockLeaseDuration-time.Minute)),
			metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("seeding expired lease: %v", err)
		}
		s, err := d.Lock(ctx, testFlow)
		if err != nil {
			t.Fatalf("Lock over expired lease = %v, want steal", err)
		}
		t.Cleanup(func() { s.Release(ctx) })

		u, err := leases.Get(ctx, lockLeaseName, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("reading lease after steal: %v", err)
		}
		if h := leaseHolder(u); h != testFlow {
			t.Fatalf("holder = %q, want %q after steal", h, testFlow)
		}
		// The server parsed and re-normalized our stamps: the
		// check-in clock reads as recent, not the dead holder's.
		acquired := lockAcquiredAt(u)
		if age := time.Since(acquired); age > 10*time.Second {
			t.Errorf("renewTime after steal = %v (age %v), want fresh", acquired, age)
		}
		if u.GetResourceVersion() == seeded.GetResourceVersion() {
			t.Error("steal did not rewrite the lease")
		}

		if err := s.Release(ctx); err != nil {
			t.Errorf("Release: %v", err)
		}
		if _, err := leases.Get(ctx, lockLeaseName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Errorf("lease must be gone after Release, Get err = %v", err)
		}
	})

	t.Run("session renews against the server", func(t *testing.T) {
		withInterval(t, &lockRenewInterval, 25*time.Millisecond)
		s, err := d.Lock(ctx, testFlow)
		if err != nil {
			t.Fatalf("Lock: %v", err)
		}
		t.Cleanup(func() { s.Release(ctx) })

		before := lockAcquiredAt(liveLease(t, leases))
		deadline := time.Now().Add(5 * time.Second)
		var after time.Time
		for time.Now().Before(deadline) {
			if after = lockAcquiredAt(liveLease(t, leases)); !after.Equal(before) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if after.Equal(before) {
			t.Fatal("renewTime never advanced past the acquire stamp")
		}
		if h := leaseHolder(liveLease(t, leases)); h != testFlow {
			t.Errorf("holder = %q, want %q", h, testFlow)
		}
		if age := time.Since(after); age > 10*time.Second || age < -10*time.Second {
			t.Errorf("renewed renewTime = %v (age %v), want a server-fresh stamp", after, age)
		}

		if err := s.Release(ctx); err != nil {
			t.Errorf("Release: %v", err)
		}
		if _, err := leases.Get(ctx, lockLeaseName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Errorf("lease must be gone after Release, Get err = %v", err)
		}
	})

	t.Run("stale resourceVersion conflicts instead of stealing", func(t *testing.T) {
		created, err := leases.Create(ctx,
			newLockLease(testNS, "other-flow", time.Now().Add(-lockLeaseDuration-time.Minute)),
			metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("seeding lease: %v", err)
		}
		stale := created.DeepCopy()

		// A renewal lands between our read and our write.
		live := liveLease(t, leases)
		live.SetLabels(map[string]string{"afon.example/bumped": "yes"})
		updated, err := leases.Update(ctx, live, metav1.UpdateOptions{})
		if err != nil {
			t.Fatalf("bumping lease: %v", err)
		}
		if updated.GetResourceVersion() == created.GetResourceVersion() {
			t.Fatal("bump did not advance resourceVersion")
		}

		takeLock(stale, testFlow, time.Now())
		if _, err := leases.Update(ctx, stale, metav1.UpdateOptions{}); !apierrors.IsConflict(err) {
			t.Fatalf("steal with a stale resourceVersion = %v, want Conflict", err)
		}
		if h := leaseHolder(liveLease(t, leases)); h != "other-flow" {
			t.Errorf("holder after failed steal = %q, want the original holder", h)
		}
		if err := leases.Delete(ctx, lockLeaseName, metav1.DeleteOptions{}); err != nil {
			t.Errorf("cleanup delete: %v", err)
		}
	})
}

// liveLease reads the lock lease from a real API server (the unit
// helpers only speak the fake).
func liveLease(t *testing.T, leases dynamic.ResourceInterface) *unstructured.Unstructured {
	t.Helper()
	u, err := leases.Get(context.Background(), lockLeaseName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading lock lease: %v", err)
	}
	return u
}
