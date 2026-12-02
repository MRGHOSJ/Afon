// k8s driver context resolution, end to end through the binary against
// a two-context kubeconfig. Both contexts point at a dead port so an
// accidental connection refuses instantly instead of hanging; no test
// here needs a cluster.
package tests

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const twoContextKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: ca
  cluster:
    server: https://127.0.0.1:1
- name: cb
  cluster:
    server: https://127.0.0.1:1
contexts:
- name: alpha
  context: {cluster: ca, user: u1}
- name: beta
  context: {cluster: cb, user: u1}
current-context: alpha
users:
- name: u1
  user: {}
`

// writeKctxFlow writes a flow whose target carries the given context
// fragment (e.g. ", context: beta" or "").
func writeKctxFlow(t *testing.T, targetFragment string) string {
	t.Helper()
	src := fmt.Sprintf(`apiVersion: afon.dev/flow/v1
kind: Flow
metadata:
  name: kctx
spec:
  target: {namespace: hello%s}
  nodes:
    - id: obj
      type: fake-object
      config: {kind: ConfigMap, name: x}
`, targetFragment)
	path := filepath.Join(t.TempDir(), "flow.yaml")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTwoContextKubeconfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(twoContextKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestK8sContextDisagreement: --context and target.context must agree;
// a mismatch fails before any connection and prints both ways out.
func TestK8sContextDisagreement(t *testing.T) {
	flow := writeKctxFlow(t, ", context: beta")
	kc := writeTwoContextKubeconfig(t)
	r := runAf(t, map[string]string{"KUBECONFIG": kc},
		"plan", "-f", flow, "--driver", "k8s", "--context", "alpha")
	wantExit(t, r, "plan")
	wantStderrContains(t, r, "disagrees", `"alpha"`, `"beta"`, "--context", "target.context")
	if strings.Contains(r.stderr, "k8s driver:") {
		t.Errorf("banner must not print when resolution fails:\n%s", r.stderr)
	}
}

// TestK8sContextFromFlow: with only the flow's target.context set, the
// banner confirms it is the context actually used, then the connection
// to the dead port fails.
func TestK8sContextFromFlow(t *testing.T) {
	flow := writeKctxFlow(t, ", context: beta")
	kc := writeTwoContextKubeconfig(t)
	r := runAf(t, map[string]string{"KUBECONFIG": kc},
		"plan", "-f", flow, "--driver", "k8s")
	wantExit(t, r, "plan")
	wantStderrContains(t, r, "k8s driver: context=beta namespace=hello")
}

// TestK8sContextMissing: neither --context nor target.context is an
// error naming both ways out — the current context is never used
// implicitly.
func TestK8sContextMissing(t *testing.T) {
	flow := writeKctxFlow(t, "")
	kc := writeTwoContextKubeconfig(t)
	r := runAf(t, map[string]string{"KUBECONFIG": kc},
		"plan", "-f", flow, "--driver", "k8s")
	wantExit(t, r, "plan")
	wantStderrContains(t, r, "--context", "spec.target.context")
}

// nonLocalKubeconfig points at a host nothing can mistake for local:
// a .invalid name (RFC 2606 — never resolves) on port 1. The refusal
// must fire before any lookup; with the gate passed, plan/apply fail
// fast on the name instead of hanging on a reachable address.
const nonLocalKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: ca
  cluster:
    server: https://nonexistent.invalid:1
contexts:
- name: alpha
  context: {cluster: ca, user: u1}
current-context: alpha
users:
- name: u1
  user: {}
`

// isolatedHome points HOME/USERPROFILE at an empty temp dir so a real
// ~/.afon/trusted-contexts can never leak into the gate tests.
func isolatedHome(t *testing.T) map[string]string {
	dir := t.TempDir()
	return map[string]string{"HOME": dir, "USERPROFILE": dir}
}

func nonLocalEnv(t *testing.T) map[string]string {
	t.Helper()
	env := isolatedHome(t)
	env["KUBECONFIG"] = writeKubeconfig(t, nonLocalKubeconfig)
	return env
}

// TestApplyRefusesNonLocalContext: apply against a server that is
// neither localhost nor RFC1918 refuses before any connection is
// attempted, naming the context, the server, and --yes.
func TestApplyRefusesNonLocalContext(t *testing.T) {
	flow := writeKctxFlow(t, ", context: alpha")
	env := nonLocalEnv(t)
	r := runAf(t, env, "apply", "-f", flow, "--driver", "k8s", "--context", "alpha")
	wantExit(t, r, "apply", "-f", flow, "--driver", "k8s", "--context", "alpha")
	wantStderrContains(t, r,
		`refusing to continue against non-local context "alpha"`,
		"https://nonexistent.invalid:1",
		"--yes",
		"trusted-contexts",
	)
	// The gate fires before the driver ever dials: no connection
	// attempt may appear (a refusal, not a failed connection).
	for _, premature := range []string{"cannot reach cluster", "reading API groups", "dial tcp"} {
		if strings.Contains(r.stderr, premature) {
			t.Errorf("refused only after connecting (%q in stderr):\n%s", premature, r.stderr)
		}
	}
}

// TestApplyYesPassesContextGate: --yes is the documented way out —
// apply sails past the trust gate and only then fails (on the
// unreachable name), with no refusal left in the output.
func TestApplyYesPassesContextGate(t *testing.T) {
	flow := writeKctxFlow(t, ", context: alpha")
	env := nonLocalEnv(t)
	r := runAf(t, env, "apply", "-f", flow, "--driver", "k8s", "--context", "alpha", "--yes")
	wantExit(t, r, "apply", "-f", flow, "--driver", "k8s", "--context", "alpha", "--yes")
	if strings.Contains(r.stderr, "refusing to continue") {
		t.Errorf("--yes must pass the gate:\n%s", r.stderr)
	}
}

// TestPlanWarnsNonLocalContext: plan never refuses — it names the
// non-local server once on stderr and keeps going (failing only on the
// unreachable name, like any plan error).
func TestPlanWarnsNonLocalContext(t *testing.T) {
	flow := writeKctxFlow(t, ", context: alpha")
	env := nonLocalEnv(t)
	r := runAf(t, env, "plan", "-f", flow, "--driver", "k8s", "--context", "alpha")
	wantExit(t, r, "plan", "-f", flow, "--driver", "k8s", "--context", "alpha")
	wantStderrContains(t, r,
		`warning: context "alpha" targets non-local server https://nonexistent.invalid:1`,
		"--yes",
	)
	if strings.Contains(r.stderr, "refusing to continue") {
		t.Errorf("plan must never refuse:\n%s", r.stderr)
	}
}
