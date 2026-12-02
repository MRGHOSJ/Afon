package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/MRGHOSJ/afon/pkg/checks"
	"github.com/MRGHOSJ/afon/pkg/engine"
	"github.com/MRGHOSJ/afon/pkg/probe"
	"github.com/MRGHOSJ/afon/pkg/schema"
	"k8s.io/client-go/kubernetes"
)

// attachPlanChecks runs the pre-flight check sections (access,
// networking) against the cluster plan/apply will touch and attaches
// the findings to the plan. k8s only: the fake driver has no cluster
// facts to check. A probe failure degrades to a skipped-check warning
// on stderr — checks are advisory, never a new way for plan to fail.
func attachPlanChecks(ctx context.Context, target schema.Target, p *engine.Plan) error {
	if flagDriver != "k8s" {
		return nil
	}
	prof, err := probePlanSections(ctx, target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: pre-flight checks skipped: %v\n", err)
		return nil
	}
	p.Warnings = checks.Run(prof, p.DesiredObjects())
	return nil
}

// probePlanSections probes just the check sections against the flow's
// target — the same kubeconfig resolution buildDriver uses
// (resolveContext → clientConfig), a client tuned like inspect's, and
// the probe subset mode so only access + networking run.
func probePlanSections(ctx context.Context, target schema.Target) (probe.ClusterProfile, error) {
	ctxName, err := resolveContext(kubeContext, target.Context)
	if err != nil {
		return probe.ClusterProfile{}, err
	}
	restCfg, err := clientConfigFor(ctxName).ClientConfig()
	if err != nil {
		return probe.ClusterProfile{}, kubeconfigError(err)
	}
	restCfg.QPS = 100
	restCfg.Burst = 200
	restCfg.Timeout = probe.ProbeTimeout
	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return probe.ClusterProfile{}, fmt.Errorf("creating client: %w", err)
	}
	return probe.Probe(ctx, probe.Input{
		Client:      cs,
		RESTConfig:  restCfg,
		KubeContext: ctxName,
		Namespace:   target.Namespace,
		Sections:    []string{"access", "networking"},
	})
}

// strictCheck enforces --strict: pre-flight warnings become a
// non-zero exit instead of advisory stderr noise. Callers print the
// plan (which carries the warnings) first, so the refusal always has
// its evidence on screen.
func strictCheck(p *engine.Plan) error {
	if !flagStrict || len(p.Warnings) == 0 {
		return nil
	}
	return fmt.Errorf("pre-flight warnings (%d): %s (fix them or drop --strict)",
		len(p.Warnings), strings.Join(p.Warnings, "; "))
}
