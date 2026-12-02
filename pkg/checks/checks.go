// Package checks turns probe facts into plan-time pre-flight findings.
// pkg/probe is the fact sheet — it must never judge; this package is
// the judgment layer: it consumes a probed profile subset (access +
// networking) plus the plan's desired objects and returns warnings an
// operator can act on before apply touches anything.
package checks

import (
	"fmt"
	"strings"

	"github.com/MRGHOSJ/afon/pkg/driver"
	"github.com/MRGHOSJ/afon/pkg/probe"
)

// Run evaluates every pre-flight check against the probed profile and
// the plan's desired objects, in check order (deterministic output).
// A nil or partially probed section means "didn't look" and its
// checks are skipped: a failed probe must never invent a warning.
func Run(prof probe.ClusterProfile, desired []driver.Object) []string {
	out := patchDenied(prof.Access)
	return append(out, ingressClass(prof.Networking, desired)...)
}

// patchDenied: apply performs server-side apply, which needs the
// patch verb on every kind the flow creates or keeps — a denied SSAR
// here means apply will fail halfway with a Forbidden error. One
// aggregated finding lists every denied kind instead of one finding
// per verb.
func patchDenied(a probe.AccessInfo) []string {
	var denied []string
	for _, c := range a.Checks {
		if c.Verb != "patch" || c.Allowed {
			continue
		}
		name := c.Resource
		if c.Group != "" {
			name = c.Group + "/" + name
		}
		denied = append(denied, name)
	}
	if len(denied) == 0 {
		return nil
	}
	return []string{fmt.Sprintf(
		"access: server-side apply needs patch, denied for %s in namespace %q (fix RBAC before apply)",
		strings.Join(denied, ", "), a.Namespace)}
}

// ingressClass: a flow that creates Ingress objects on a cluster with
// no IngressClass — no controller installed — deploys routing that
// will never serve traffic; the same goes for an unclassified Ingress
// when no class is marked default. IngressClasses nil means the list
// call failed (didn't look): skip rather than invent "no controller".
func ingressClass(n probe.NetworkingInfo, desired []driver.Object) []string {
	if n.IngressClasses == nil {
		return nil
	}
	hasIngress, unclassified := false, false
	for _, o := range desired {
		if o.Group != "networking.k8s.io" || o.Kind != "Ingress" {
			continue
		}
		hasIngress = true
		if ingressClassName(o) == "" {
			unclassified = true
		}
	}
	if !hasIngress {
		return nil
	}
	if len(n.IngressClasses) == 0 {
		return []string{"networking: flow creates Ingress objects but the cluster has no IngressClass — install an ingress controller first"}
	}
	if unclassified && !hasDefaultClass(n.IngressClasses) {
		return []string{"networking: Ingress without spec.ingressClassName and no default IngressClass — set the class or mark one class default"}
	}
	return nil
}

// ingressClassName reads spec.ingressClassName off a desired object's
// full-document Data (objectFromDoc stores the whole document).
func ingressClassName(o driver.Object) string {
	spec, _ := o.Data["spec"].(map[string]any)
	if spec == nil {
		return ""
	}
	name, _ := spec["ingressClassName"].(string)
	return name
}

func hasDefaultClass(classes []probe.IngressClassInfo) bool {
	for _, c := range classes {
		if c.IsDefault {
			return true
		}
	}
	return false
}
