package checks

import (
	"strings"
	"testing"

	"github.com/MRGHOSJ/afon/pkg/driver"
	"github.com/MRGHOSJ/afon/pkg/probe"
)

func ingressObj(name, className string) driver.Object {
	data := map[string]any{"spec": map[string]any{}}
	if className != "" {
		data["spec"].(map[string]any)["ingressClassName"] = className
	}
	return driver.Object{
		Group: "networking.k8s.io", Version: "v1", Kind: "Ingress",
		Namespace: "demo", Name: name, Data: data,
	}
}

func TestPatchDenied(t *testing.T) {
	allowed := probe.AccessCheck{Group: "apps", Resource: "deployments", Verb: "patch", Allowed: true}
	deniedDeploy := probe.AccessCheck{Group: "apps", Resource: "deployments", Verb: "patch", Allowed: false}
	deniedCM := probe.AccessCheck{Resource: "configmaps", Verb: "patch", Allowed: false}
	// Denied non-patch verbs are prune/wait concerns, not this check.
	deniedDelete := probe.AccessCheck{Resource: "pods", Verb: "delete", Allowed: false}

	t.Run("all patch allowed", func(t *testing.T) {
		got := patchDenied(probe.AccessInfo{Namespace: "demo", Checks: []probe.AccessCheck{allowed}})
		if got != nil {
			t.Fatalf("findings = %v, want none", got)
		}
	})

	t.Run("denied patch aggregated into one finding", func(t *testing.T) {
		got := patchDenied(probe.AccessInfo{Namespace: "demo", Checks: []probe.AccessCheck{allowed, deniedDeploy, deniedDelete, deniedCM}})
		if len(got) != 1 {
			t.Fatalf("findings = %v, want exactly one", got)
		}
		if !strings.Contains(got[0], "apps/deployments, configmaps") {
			t.Errorf("finding = %q, want denied kinds in order", got[0])
		}
		if !strings.Contains(got[0], `namespace "demo"`) {
			t.Errorf("finding = %q, want the namespace", got[0])
		}
	})

	t.Run("denied non-patch ignored", func(t *testing.T) {
		got := patchDenied(probe.AccessInfo{Namespace: "demo", Checks: []probe.AccessCheck{deniedDelete}})
		if got != nil {
			t.Fatalf("findings = %v, want none for a denied delete", got)
		}
	})

	t.Run("section never probed", func(t *testing.T) {
		if got := patchDenied(probe.AccessInfo{}); got != nil {
			t.Fatalf("findings = %v, want none for an empty profile", got)
		}
	})
}

func TestIngressClass(t *testing.T) {
	classes := func(names ...probe.IngressClassInfo) []probe.IngressClassInfo {
		// append keeps the slice non-nil even with zero names:
		// probed-and-none, never "did not look".
		return append([]probe.IngressClassInfo{}, names...)
	}
	nginx := probe.IngressClassInfo{Name: "nginx", Controller: "ingress-nginx.org", IsDefault: true}
	other := probe.IngressClassInfo{Name: "other", Controller: "example.com/other"}

	t.Run("no classes and flow creates ingress", func(t *testing.T) {
		got := ingressClass(probe.NetworkingInfo{IngressClasses: classes()}, []driver.Object{ingressObj("web", "nginx")})
		if len(got) != 1 || !strings.Contains(got[0], "no IngressClass") {
			t.Fatalf("findings = %v, want the no-controller warning", got)
		}
	})

	t.Run("classes nil means did not look", func(t *testing.T) {
		got := ingressClass(probe.NetworkingInfo{}, []driver.Object{ingressObj("web", "")})
		if got != nil {
			t.Fatalf("findings = %v, want none when the list failed", got)
		}
	})

	t.Run("explicit class resolves against a default-less cluster", func(t *testing.T) {
		got := ingressClass(probe.NetworkingInfo{IngressClasses: classes(other)}, []driver.Object{ingressObj("web", "other")})
		if got != nil {
			t.Fatalf("findings = %v, want none", got)
		}
	})

	t.Run("unclassified ingress without default class", func(t *testing.T) {
		got := ingressClass(probe.NetworkingInfo{IngressClasses: classes(other)}, []driver.Object{ingressObj("web", "")})
		if len(got) != 1 || !strings.Contains(got[0], "ingressClassName") {
			t.Fatalf("findings = %v, want the unclassified warning", got)
		}
	})

	t.Run("unclassified ingress with default class", func(t *testing.T) {
		got := ingressClass(probe.NetworkingInfo{IngressClasses: classes(nginx)}, []driver.Object{ingressObj("web", "")})
		if got != nil {
			t.Fatalf("findings = %v, want none", got)
		}
	})

	t.Run("no ingress in the flow", func(t *testing.T) {
		cm := driver.Object{Kind: "ConfigMap", Namespace: "demo", Name: "web"}
		got := ingressClass(probe.NetworkingInfo{IngressClasses: classes()}, []driver.Object{cm})
		if got != nil {
			t.Fatalf("findings = %v, want none without an Ingress", got)
		}
	})

	t.Run("kind Ingress in another group does not count", func(t *testing.T) {
		other := driver.Object{Group: "example.com", Version: "v1", Kind: "Ingress", Name: "web"}
		got := ingressClass(probe.NetworkingInfo{IngressClasses: classes()}, []driver.Object{other})
		if got != nil {
			t.Fatalf("findings = %v, want none for a foreign kind", got)
		}
	})
}

func TestRunOrderIsDeterministic(t *testing.T) {
	prof := probe.ClusterProfile{
		Access: probe.AccessInfo{
			Namespace: "demo",
			Checks:    []probe.AccessCheck{{Resource: "configmaps", Verb: "patch", Allowed: false}},
		},
		Networking: probe.NetworkingInfo{IngressClasses: []probe.IngressClassInfo{}},
	}
	desired := []driver.Object{ingressObj("web", "")}
	first := Run(prof, desired)
	if len(first) != 2 {
		t.Fatalf("findings = %v, want access then networking", first)
	}
	if !strings.HasPrefix(first[0], "access:") || !strings.HasPrefix(first[1], "networking:") {
		t.Fatalf("order = %v, want access first", first)
	}
	for i := 0; i < 5; i++ {
		again := Run(prof, desired)
		if len(again) != 2 || again[0] != first[0] || again[1] != first[1] {
			t.Fatalf("run %d = %v, want stable output", i, again)
		}
	}
}
