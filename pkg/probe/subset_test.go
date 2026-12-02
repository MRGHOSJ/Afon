package probe_test

import (
	"context"
	"testing"
	"time"

	"github.com/MRGHOSJ/afon/pkg/probe"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// stubReviews: the fake clientset's default create path cannot
// SSA-convert the review types, so both need explicit stubs (same as
// the internal access tests).
func stubReviews(client *fake.Clientset) {
	client.PrependReactor("create", "selfsubjectrulesreviews",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			req := action.(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectRulesReview)
			return true, req.DeepCopy(), nil
		})
	client.PrependReactor("create", "selfsubjectaccessreviews",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			sar := action.(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
			out := sar.DeepCopy()
			out.Status.Allowed = true
			return true, out, nil
		})
}

// TestProbeSectionSubset: a subset run executes only the named
// sections — pre-flight checks probe access+networking and must never
// pay for (or trip on) the version gate. Skipped sections are absent
// from the Sections map.
func TestProbeSectionSubset(t *testing.T) {
	client := fake.NewClientset()
	stubReviews(client)
	prof, err := probe.Probe(context.Background(), probe.Input{
		Client:    client,
		Namespace: "demo",
		Sections:  []string{"access", "networking"},
		Now:       func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("Probe() error = %v, want a subset profile", err)
	}
	for _, ran := range []string{"access", "networking"} {
		if _, ok := prof.Sections[ran]; !ok {
			t.Errorf("section %q did not run", ran)
		}
	}
	for _, skipped := range []string{"version", "identity", "health", "nodes", "storage", "discovery", "namespace"} {
		if _, ok := prof.Sections[skipped]; ok {
			t.Errorf("section %q ran despite the subset filter", skipped)
		}
	}
	if len(prof.Errors) != 0 {
		t.Errorf("errors = %v, want none from a clean fake cluster", prof.Errors)
	}
}

// TestProbeSectionEmptyMeansAll: Sections empty is the inspect path —
// every section runs.
func TestProbeSectionEmptyMeansAll(t *testing.T) {
	client := fake.NewClientset()
	stubReviews(client)
	prof, err := probe.Probe(context.Background(), probe.Input{
		Client:    client,
		Namespace: "demo",
		Now:       func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	for _, ran := range []string{"identity", "version", "access", "networking"} {
		if _, ok := prof.Sections[ran]; !ok {
			t.Errorf("section %q did not run in full mode", ran)
		}
	}
}
