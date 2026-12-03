#!/usr/bin/env bash
# Full-cluster e2e for Afon: plan -> apply -> break -> automatic
# rollback -> history -> status -> converged re-plan, against a kind
# cluster running the frontend/backend/Ingress example.
#
# Runs in CI (.github/workflows/e2e.yaml) and by hand on a fresh clone:
#
#   prerequisites: docker, kind, kubectl, curl, go, git
#   (Windows: run from WSL2 with the Docker Desktop WSL2 backend, or
#    Git Bash + Docker Desktop. Ports 80/443 must be free.)
#
#   bash scripts/e2e.sh
#
# Knobs:
#   KEEP_CLUSTER=1       don't delete the cluster on exit
#   E2E_CLUSTER=name     cluster name (context becomes kind-<name>)
#   E2E_LOG_DIR=path     where logs/artifacts land (default ./e2e-artifacts)
#
# Determinism: every image the cluster runs is built here and loaded
# with `kind load docker-image` - nothing is pulled from ghcr/Docker
# Hub by the workloads (infra exceptions: the kindest/node image and
# the registry.k8s.io ingress-nginx images - see kind.yaml and
# ingress-nginx.yaml headers).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
EXAMPLE="$REPO_ROOT/examples/frontend-backend"
FLOW="$EXAMPLE/flow.yaml"
NS="frontend-backend"
CLUSTER="${E2E_CLUSTER:-afon-e2e}"
CONTEXT="${E2E_CONTEXT:-kind-$CLUSTER}"
LOG_DIR="${E2E_LOG_DIR:-$REPO_ROOT/e2e-artifacts}"
KEEP_CLUSTER="${KEEP_CLUSTER:-0}"

# Pinned infra (single source of truth; the workflow pins the matching
# kubectl). kind v0.33.0's default node image is k8s 1.37, which is
# outside ingress-nginx v1.15.1's supported matrix (1.31-1.35), so the
# node image is pinned explicitly to the 1.35.8 image built by that
# same kind release.
KIND_NODE_IMAGE="kindest/node:v1.35.8@sha256:07b2536e30b803ed61d1677a79df6115f798ce64c80f9e22f6ed45afd09323c0"

IMG_FRONTEND="afon-e2e/frontend:dev"
IMG_BACKEND="afon-e2e/backend:dev"

mkdir -p "$LOG_DIR"
LOG_DIR="$(cd "$LOG_DIR" && pwd)"

BROKE_DEPLOY=0
GOOD_DEPLOY=""
STEP=""

step() {
  STEP="$1"
  echo ""
  echo "==> $1"
}

fail() {
  echo "FAIL: $1" >&2
  exit 1
}

# assert_contains <file> <pattern> <what>
assert_contains() {
  grep -Eq "$2" "$1" || {
    echo "--- last 40 lines of $1 ---" >&2
    tail -n 40 "$1" >&2 || true
    fail "$3 (pattern not found: $2)"
  }
}

assert_not_contains() {
  if grep -Eq "$2" "$1"; then
    echo "--- matching lines in $1 ---" >&2
    grep -En "$2" "$1" >&2 || true
    fail "$3 (forbidden pattern found: $2)"
  fi
}

# Diagnostics + teardown on ANY exit (success, assertion failure,
# set -e trip). Restores the broken fixture first so a failed run
# never leaves the tree dirty.
cleanup() {
  local rc=$?
  set +e
  if [ "$BROKE_DEPLOY" = "1" ]; then
    echo "restoring deploy/backend.yaml"
    # Restore from the startup snapshot, not `git checkout`: the file
    # may be untracked (fresh clone, pre-first-commit) where checkout
    # refuses the pathspec.
    if [ -n "$GOOD_DEPLOY" ]; then
      cp "$GOOD_DEPLOY" "$EXAMPLE/deploy/backend.yaml"
    fi
    BROKE_DEPLOY=0
  fi
  if [ "$rc" -ne 0 ]; then
    echo ""
    echo "=== e2e failed at step: ${STEP:-<startup>} (exit $rc) - collecting diagnostics into $LOG_DIR ==="
    kubectl get all,ingress -A -o yaml >"$LOG_DIR/kubectl-get-all.yaml" 2>/dev/null
    kubectl describe nodes >"$LOG_DIR/describe-nodes.txt" 2>/dev/null
    kubectl describe pods,deployments,services,ingress -n "$NS" \
      >"$LOG_DIR/describe-$NS.txt" 2>/dev/null
    kubectl get events -A --sort-by=.lastTimestamp >"$LOG_DIR/events.txt" 2>/dev/null
    kubectl get secrets -n "$NS" -l afon.dev/release-flow -o yaml \
      >"$LOG_DIR/release-secrets.yaml" 2>/dev/null
    echo "(diagnostics written; also see $LOG_DIR/*.txt from the run itself)"
  fi
  if [ "$KEEP_CLUSTER" != "1" ]; then
    kind delete cluster --name "$CLUSTER" >/dev/null 2>&1
  else
    echo "KEEP_CLUSTER=1 - leaving cluster $CLUSTER running"
  fi
  exit "$rc"
}
trap cleanup EXIT

# fetch <url> <pattern> <outfile>: curl with the milestone's retry
# flags plus an outer loop for HTTP-level retries (Ingress backends
# come up a few seconds after the pods are Ready).
fetch() {
  local url="$1" pattern="$2" out="$3"
  local i
  for i in $(seq 1 30); do
    if curl -fsS --retry 10 --retry-delay 2 --retry-connrefused --max-time 10 \
      "$url" >"$out" 2>/dev/null && grep -q "$pattern" "$out"; then
      return 0
    fi
    sleep 2
  done
  echo "--- last fetch of $url ---" >&2
  cat "$out" >&2 || true
  fail "GET $url never returned a body matching '$pattern'"
}

# wait_job <namespace> <name>: the vendored ingress-nginx manifest sets
# ttlSecondsAfterFinished: 0, so a completed job can be garbage
# collected before we ever see it - "gone after we applied it" means
# completed, not missing. A Failed condition is fatal.
wait_job() {
  local ns="$1" name="$2" i phase failed
  for i in $(seq 1 60); do
    if ! kubectl get job -n "$ns" "$name" >/dev/null 2>&1; then
      return 0
    fi
    phase="$(kubectl get job -n "$ns" "$name" -o jsonpath='{.status.conditions[?(@.type=="Complete")].status}' 2>/dev/null || true)"
    [ "$phase" = "True" ] && return 0
    failed="$(kubectl get job -n "$ns" "$name" -o jsonpath='{.status.conditions[?(@.type=="Failed")].status}' 2>/dev/null || true)"
    [ "$failed" = "True" ] && fail "job $ns/$name failed"
    sleep 2
  done
  fail "timeout waiting for job $ns/$name"
}

step "prerequisites"
for bin in docker kind kubectl curl go; do
  command -v "$bin" >/dev/null 2>&1 || fail "missing prerequisite: $bin"
done
if ! docker info >/dev/null 2>&1; then
  fail "docker daemon is not running"
fi
# Snapshot the pristine manifest: the break step cp-s over it, and both
# the restore step and the failure trap restore from this copy - a
# `git checkout` cannot restore an untracked file (pre-first-commit).
GOOD_DEPLOY="$(mktemp -d)/backend.yaml.good"
cp "$EXAMPLE/deploy/backend.yaml" "$GOOD_DEPLOY"
# Cold action cache so the plan assertions hold identically on a fresh
# clone and a second run (cached image-ref keys otherwise flip plan
# lines from will-run to cached). Only the action cache lives here -
# release history is in the cluster, wiped per run with the namespace.
rm -rf "$EXAMPLE/.afon"

step "build afon + app images"
case "$(uname -s)" in
  Linux | Darwin) AFON_SUFFIX="" ;;
  *) AFON_SUFFIX=".exe" ;; # Git Bash / MSYS
esac
AFON="$(mktemp -d)/afon$AFON_SUFFIX"
(go build -o "$AFON" ./cmd/afon) >"$LOG_DIR/build-afon.log" 2>&1 \
  || { cat "$LOG_DIR/build-afon.log" >&2; fail "go build ./cmd/afon"; }

# Static linux binaries for the scratch images. GOARCH follows the host
# so Apple Silicon hand-runs build arm64 images that match the node.
ARCH="$(go env GOARCH)"
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build \
  -o "$EXAMPLE/frontend/server" ./examples/frontend-backend/frontend \
  >"$LOG_DIR/build-frontend.log" 2>&1 \
  || { cat "$LOG_DIR/build-frontend.log" >&2; fail "build frontend"; }
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build \
  -o "$EXAMPLE/backend/server" ./examples/frontend-backend/backend \
  >"$LOG_DIR/build-backend.log" 2>&1 \
  || { cat "$LOG_DIR/build-backend.log" >&2; fail "build backend"; }
docker build -q -t "$IMG_FRONTEND" "$EXAMPLE/frontend" >/dev/null
docker build -q -t "$IMG_BACKEND" "$EXAMPLE/backend" >/dev/null

step "kind cluster $CLUSTER"
if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  echo "reusing existing cluster $CLUSTER"
else
  # Port preflight: extraPortMappings bind host 80/443; anything
  # already listening there makes `kind create` fail with a cryptic
  # docker error, so check first. (Skipped when reusing a cluster -
  # the listener would be our own node container.)
  for port in 80 443; do
    if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
      exec 3>&- 3<&-
      fail "host port $port is already in use (needed by the Ingress); free it and re-run"
    fi
  done
  kind create cluster --name "$CLUSTER" \
    --config "$EXAMPLE/kind.yaml" \
    --image "$KIND_NODE_IMAGE" \
    --wait 180s >"$LOG_DIR/kind-create.log" 2>&1 \
    || { cat "$LOG_DIR/kind-create.log" >&2; fail "kind create cluster"; }
fi
kubectl config use-context "$CONTEXT" >/dev/null

step "load test images into the cluster"
# Order matters: images are built before this line and the cluster
# exists above - `kind load` needs both.
kind load docker-image "$IMG_FRONTEND" "$IMG_BACKEND" --name "$CLUSTER" \
  >"$LOG_DIR/kind-load.log" 2>&1 \
  || { cat "$LOG_DIR/kind-load.log" >&2; fail "kind load docker-image"; }

step "install ingress-nginx (pinned, vendored)"
kubectl apply -f "$EXAMPLE/ingress-nginx.yaml" >"$LOG_DIR/ingress-install.log" 2>&1 \
  || { cat "$LOG_DIR/ingress-install.log" >&2; fail "apply ingress-nginx"; }
wait_job ingress-nginx ingress-nginx-admission-create
wait_job ingress-nginx ingress-nginx-admission-patch
kubectl rollout status deployment/ingress-nginx-controller -n ingress-nginx \
  --timeout=180s >"$LOG_DIR/ingress-rollout.log" 2>&1 \
  || { cat "$LOG_DIR/ingress-rollout.log" >&2; fail "ingress-nginx rollout"; }
# The validating webhook is failurePolicy: Fail. Both cert jobs are
# done, so nothing chases the object; deleting it means our Ingress
# can never fail closed on a webhook blip.
kubectl delete validatingwebhookconfiguration ingress-nginx-admission \
  --ignore-not-found >/dev/null

step "target namespace (plan refuses a missing one)"
# Fresh namespace every run keeps release numbering deterministic
# (history must read v1/v2/v3) and clears last run's objects.
if kubectl get ns "$NS" >/dev/null 2>&1; then
  kubectl delete ns "$NS" --wait=true >/dev/null
fi
kubectl create namespace "$NS" >/dev/null

step "plan (asserts the k8s plan header, live)"
PLAN1="$LOG_DIR/1-plan.txt"
"$AFON" plan -f "$FLOW" --driver k8s --context "$CONTEXT" \
  >"$PLAN1" 2>&1 || { cat "$PLAN1" >&2; fail "afon plan"; }
grep -qx "driver: k8s context: $CONTEXT namespace: $NS force: off prune: on" \
  "$PLAN1" || { cat "$PLAN1" >&2; fail "plan header line"; }
# Cold plan: action outputs are unknown until they run, so the apply
# node is known-after-apply (not create) and the three actions queue.
assert_contains "$PLAN1" "^  apply +resource +known-after-apply" \
  "fresh plan: apply deferred until inputs are known"
assert_contains "$PLAN1" "summary: .*3 will-run" "fresh plan: three actions queued"

step "apply (v1) - both Deployments, Ingress address, routed requests"
APPLY1="$LOG_DIR/2-apply.txt"
"$AFON" apply -f "$FLOW" --driver k8s --context "$CONTEXT" --auto-approve \
  >"$APPLY1" 2>&1 || { cat "$APPLY1" >&2; fail "afon apply"; }
kubectl rollout status deployment/frontend -n "$NS" --timeout=120s
kubectl rollout status deployment/backend -n "$NS" --timeout=120s

# Ingress status is written asynchronously after admission (the
# vendored controller publishes --publish-status-address=localhost).
ADDR=""
for i in $(seq 1 30); do
  ADDR="$(kubectl get ingress app -n "$NS" \
    -o jsonpath='{.status.loadBalancer.ingress[0].ip}{.status.loadBalancer.ingress[0].hostname}' \
    2>/dev/null || true)"
  [ -n "$ADDR" ] && break
  sleep 2
done
[ -n "$ADDR" ] || fail "ingress app never got a status address"
echo "ingress address: $ADDR"

fetch "http://localhost/" "AFON-E2E-FRONTEND" "$LOG_DIR/curl-root.html"
fetch "http://localhost/api/hello" "AFON-E2E-BACKEND" "$LOG_DIR/curl-api.json"
fetch "http://localhost/frontend-info" "AFON-E2E-BACKEND" "$LOG_DIR/curl-info.json"

step "re-plan after v1 (converged: cached actions, none resource)"
PLAN2="$LOG_DIR/3-plan-warm.txt"
"$AFON" plan -f "$FLOW" --driver k8s --context "$CONTEXT" \
  >"$PLAN2" 2>&1 || { cat "$PLAN2" >&2; fail "afon plan (warm)"; }
assert_contains "$PLAN2" "^  apply +resource +none" "warm plan: apply=none"
assert_not_contains "$PLAN2" "^  apply +(create|update|delete)" "warm plan: no diffs"

step "break: readiness probe on a closed port (never a missing image)"
cp "$EXAMPLE/fixtures/backend-broken.yaml" "$EXAMPLE/deploy/backend.yaml"
BROKE_DEPLOY=1

step "apply broken v2 - must fail and auto-rollback to release 1"
APPLY2="$LOG_DIR/4-apply-broken.txt"
set +e
"$AFON" apply -f "$FLOW" --driver k8s --context "$CONTEXT" \
  --auto-approve --wait-timeout 30s >"$APPLY2" 2>&1
rc=$?
set -e
cat "$APPLY2"
[ "$rc" -ne 0 ] || fail "broken apply unexpectedly succeeded"
assert_contains "$APPLY2" "rolling back to release 1" "auto-rollback notice"

step "history: v1 succeeded, v2 failed, v3 succeeded via auto-rollback"
# The rollback re-applies the good release and records its own entry:
# status succeeded, trigger auto — the automatic failure rollback (see
# rollback_test.go - Status is succeeded, Trigger and RolledBackTo mark
# the restore).
HISTORY="$LOG_DIR/5-history.txt"
"$AFON" history -f "$FLOW" --driver k8s --context "$CONTEXT" \
  >"$HISTORY" 2>&1 || { cat "$HISTORY" >&2; fail "afon history"; }
cat "$HISTORY"
assert_contains "$HISTORY" "^1[ ]+succeeded" "history row 1 succeeded"
assert_contains "$HISTORY" "^2[ ]+failed" "history row 2 failed"
assert_contains "$HISTORY" "^3[ ]+succeeded[ ]+auto" "history row 3 auto-rollback succeeded"

step "status against the auto-rollback release (live == restored v1)"
STATUS="$LOG_DIR/6-status.txt"
"$AFON" status -f "$FLOW" --driver k8s --context "$CONTEXT" \
  >"$STATUS" 2>&1 || { cat "$STATUS" >&2; fail "afon status"; }
cat "$STATUS"
assert_contains "$STATUS" "release v3: succeeded \(auto" "status names v3 as auto-rollback restore"
# 5 = 2 Deployments + 2 Services + 1 Ingress, the full example
# inventory (matches history's OBJECTS column).
assert_contains "$STATUS" "^  ok 5$" "status reports all 5 objects ok"
assert_not_contains "$STATUS" "^  (missing|changed|recreated|extra)[ ]" \
  "status shows no drift after rollback"

step "plan with the broken file still on disk: exactly one update"
# Rollback restored v1 in the cluster while the broken manifest is
# still the desired state on disk. The failed apply already rendered
# and cached the broken content, so plan has the output, diffs it
# against live, and must show precisely the readiness-probe update
# back - no creates, no deletes.
PLAN3="$LOG_DIR/7-plan-broken-desired.txt"
"$AFON" plan -f "$FLOW" --driver k8s --context "$CONTEXT" \
  >"$PLAN3" 2>&1 || { cat "$PLAN3" >&2; fail "afon plan (broken desired)"; }
cat "$PLAN3"
assert_contains "$PLAN3" "^  manifests +action +cached" \
  "broken desired: failed apply's render is cached"
assert_contains "$PLAN3" "^  apply +resource +update" "broken-desired plan: apply=update"
assert_contains "$PLAN3" "summary: .*1 update" "exactly one update entry"
assert_not_contains "$PLAN3" "summary: .*(create|delete)" "no creates or deletes"

step "restore the good manifest; plan converges to none"
cp "$GOOD_DEPLOY" "$EXAMPLE/deploy/backend.yaml"
BROKE_DEPLOY=0
PLAN4="$LOG_DIR/8-plan-restored.txt"
"$AFON" plan -f "$FLOW" --driver k8s --context "$CONTEXT" \
  >"$PLAN4" 2>&1 || { cat "$PLAN4" >&2; fail "afon plan (restored)"; }
assert_contains "$PLAN4" "^  apply +resource +none" "restored plan: apply=none"
assert_not_contains "$PLAN4" "^  apply +(create|update|delete)" "restored plan: no diffs"

step "concurrency: two applies race the target lock"
# The loser must refuse before reserving a release sequence (design
# rule 6: no history row) while the winner applies. Flipping
# readinessProbe.periodSeconds gives the winner a real rollout to wait
# out, so the lease is held for the whole contention window.
sed -i.bak 's/periodSeconds: 2/periodSeconds: 3/' "$EXAMPLE/deploy/backend.yaml"
rm -f "$EXAMPLE/deploy/backend.yaml.bak"
BROKE_DEPLOY=1
WIN_LOG="$LOG_DIR/9-conc-winner.txt"
"$AFON" apply -f "$FLOW" --driver k8s --context "$CONTEXT" --auto-approve \
  --wait-timeout 90s >"$WIN_LOG" 2>&1 &
PID_WIN=$!
# The winner holds afon-lock from early in its run; fire the loser only
# once the lease exists and is still fresh (< fresh window), so the
# refusal path is deterministic.
for i in $(seq 1 60); do
  if kubectl get lease afon-lock -n "$NS" >/dev/null 2>&1; then break; fi
  sleep 0.5
done
kubectl get lease afon-lock -n "$NS" >/dev/null 2>&1 \
  || { cat "$WIN_LOG" >&2; fail "winner never took the target lock"; }
LOSE_LOG="$LOG_DIR/10-conc-loser.txt"
set +e
"$AFON" apply -f "$FLOW" --driver k8s --context "$CONTEXT" --auto-approve \
  >"$LOSE_LOG" 2>&1
rc_lose=$?
set -e
set +e
wait "$PID_WIN"
rc_win=$?
set -e
cat "$LOSE_LOG"
[ "$rc_win" -eq 0 ] || { cat "$WIN_LOG" >&2; fail "winning apply exited $rc_win"; }
[ "$rc_lose" -ne 0 ] || { cat "$WIN_LOG" >&2; fail "losing apply unexpectedly succeeded"; }
assert_contains "$LOSE_LOG" "another apply is in progress: target lock" \
  "loser refused with the lock error"
HIST_RACE="$LOG_DIR/11-history-after-race.txt"
"$AFON" history -f "$FLOW" --driver k8s --context "$CONTEXT" \
  >"$HIST_RACE" 2>&1 || { cat "$HIST_RACE" >&2; fail "history after race"; }
assert_contains "$HIST_RACE" "^4[ ]+succeeded" "winner recorded as row 4"
rows="$(grep -cE '^[0-9]+[ ]' "$HIST_RACE" || true)"
[ "$rows" = "4" ] || {
  cat "$HIST_RACE" >&2
  fail "history has $rows rows, want 4 (the loser left no row)"
}
# Restore the manifest; the cluster keeps periodSeconds 3 until the
# next apply reverts it - that diff is the lock holder's work below.
cp "$GOOD_DEPLOY" "$EXAMPLE/deploy/backend.yaml"
BROKE_DEPLOY=0

step "concurrency: kill -9 the holder, next apply steals after expiry"
KILL_LOG="$LOG_DIR/12-conc-killed.txt"
"$AFON" apply -f "$FLOW" --driver k8s --context "$CONTEXT" --auto-approve \
  --wait-timeout 90s >"$KILL_LOG" 2>&1 &
PID_KILL=$!
for i in $(seq 1 60); do
  if kubectl get lease afon-lock -n "$NS" >/dev/null 2>&1; then break; fi
  sleep 0.5
done
kubectl get lease afon-lock -n "$NS" >/dev/null 2>&1 \
  || { cat "$KILL_LOG" >&2; fail "holder never took the target lock"; }
# Its pending record must land before the kill: Start writes it right
# after the lock, so one history read (about a second) finds row 5.
HIST_PEND="$LOG_DIR/13-history-pending.txt"
for i in $(seq 1 10); do
  "$AFON" history -f "$FLOW" --driver k8s --context "$CONTEXT" \
    >"$HIST_PEND" 2>&1 || true
  if grep -qE '^5[ ]+pending' "$HIST_PEND"; then break; fi
  sleep 0.5
done
grep -qE '^5[ ]+pending' "$HIST_PEND" || {
  cat "$HIST_PEND" >&2
  cat "$KILL_LOG" >&2
  fail "holder never reached a pending record"
}
kill -9 "$PID_KILL" 2>/dev/null || fail "kill -9 $PID_KILL"
# The lease survives the kill: no Release ran, only expiry reclaims it.
kubectl get lease afon-lock -n "$NS" >/dev/null 2>&1 \
  || fail "lease vanished after kill -9"
sleep 12 # past the fresh window: a fresh lease refuses instead of waiting
STEAL_LOG="$LOG_DIR/14-conc-steal.txt"
KILLED_AT="$(date +%s)"
set +e
"$AFON" apply -f "$FLOW" --driver k8s --context "$CONTEXT" --auto-approve \
  >"$STEAL_LOG" 2>&1
rc_steal=$?
set -e
NOW_AT="$(date +%s)"
cat "$STEAL_LOG"
[ "$rc_steal" -eq 0 ] || { cat "$STEAL_LOG" >&2; fail "apply after kill -9 exited $rc_steal"; }
elapsed=$((NOW_AT - KILLED_AT))
# From the kill: at most the 30s lease expiry plus polling overhead.
# The lease was mid-life when this apply started, so it must also have
# waited (poll-until-expiry) rather than proceeding instantly.
[ "$elapsed" -le 50 ] || fail "steal took ${elapsed}s after kill -9, want <= 50s"
[ "$elapsed" -ge 15 ] || fail "steal took ${elapsed}s: expiry wait never happened"
kubectl get lease afon-lock -n "$NS" >/dev/null 2>&1 \
  && fail "stealing apply did not release the lease"
HIST_STEAL="$LOG_DIR/15-history-after-steal.txt"
"$AFON" history -f "$FLOW" --driver k8s --context "$CONTEXT" \
  >"$HIST_STEAL" 2>&1 || { cat "$HIST_STEAL" >&2; fail "history after steal"; }
# The killed run was pending when observed above; the stealing apply's
# Start then marks the interrupted record failed (never finalized).
assert_contains "$HIST_STEAL" "^5[ ]+failed" \
  "killed apply marked failed (interrupted by the next run)"
assert_contains "$HIST_STEAL" "^6[ ]+succeeded" "stealing apply recorded as row 6"

echo ""
echo "PASS: full lifecycle green (plan, apply, break, auto-rollback, history, status, convergence)"
echo "      plus target-lock concurrency (contention refusal, kill -9 expiry steal)"
echo "      logs in $LOG_DIR"