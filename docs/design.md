# Afon design doc

Status: **internal ADR archive** (not user documentation) · Scope: the thin slice (prebuilt image → plan → apply → wait → release → rollback), plus the apply safeguards settled before release records

> Sections below mix settled decisions with notes on direction. Where this
> file and the shipped code disagree, code wins — the user-facing contract
> is the [README status table](https://github.com/MRGHOSJ/afon#status) and
> the rest of `docs/`.

Afon is a local-first CLI for Kubernetes delivery. This document fixes four decisions the engine depends on: how nodes behave (action vs. resource), what the cluster profile contains, what a release record stores, and what a flow file looks like. Anything not covered here is out of scope for v1.

## 1. Action vs. resource model

Every node in a flow is one of two kinds. The kind belongs to the **node type**, registered in code. Users never write it in YAML.

| | Action | Resource |
|---|---|---|
| Examples | `git-source`, `image-build`, `image-ref` | `k8s-apply`, `fake-object` |
| Meaning | Runs something, produces outputs (digest, commit SHA, scan result) | Describes objects that should exist in the cluster |
| Identity | Content-addressed: hash of its inputs | Name and namespace in the cluster, tracked by an inventory |
| Plan means | Compute the cache key and compare it to the last release: `cached` or `will run` | Server-side dry-run apply, then diff against live objects: `create`, `update`, `none`, `delete` |
| Skipped when | Key matches and outputs are still valid | No diff |

**Plan is read-only.** It never executes an action. It only reports whether one would run, which keeps the preview trustworthy.

**Cache key for actions:**

```
key = sha256(canonicalJSON{ type, typeVersion, resolvedConfig })
```

- Canonical JSON (sorted keys, no whitespace, numbers normalized so `1` and `1.0` hash alike), or equal inputs hash differently between runs.
- `resolvedConfig` has all `${...}` references substituted with their resolved values, so upstream outputs enter the key only through what this node actually references (rule 3 below).
- `typeVersion` is included so a change to a node's code invalidates its cache.
- A cache hit is **trusted, not verified** — `Store.Verify` is a Phase-2 stub that always returns true. The intended rule: a recorded image digest is only valid if the registry still has it.
- Scans carry a time or database dimension (Trivy DB version, or a 24h TTL) — **not implemented** (no scanner nodes exist). An unchanged image can gain new CVEs, so a cached "clean" result must expire once scans ship.
- Secrets enter the key as a reference name, never as a value.

**Outputs feed resources.** `image-build` outputs a digest, and the manifests consume it. Deploys are by digest, never by tag, so a rollback restores exactly what ran before.

**Execution:** nodes whose dependencies are complete run in parallel (`errgroup`). On a failure the executor stops scheduling, lets in-flight nodes finish or cancel, and records exactly what succeeded. No release is marked `succeeded` unless the flow completed.

**Node interfaces (implemented in `pkg/engine`).** The kind belongs to the type, so the contract splits:

```go
type Base interface {
    Type() string; TypeVersion() string; Kind() Kind
    Validate(cfg Config) error
    DeclaredOutputs() []string
}
type ActionType  interface { Base; Run(ctx, cfg Config, in Inputs) (Outputs, error) }
type ResourceType interface { Base; Desired(ctx, cfg Config, in Inputs) ([]driver.Object, error) }
```

Only `ActionType.Run` has side effects. The engine owns the cache check (compute key, ask the store, mark `cached` or call `Run`) and owns every driver call (`Desired` only declares what should exist). Plan is read-only by construction: it never calls `Run`.

### Phase 2 engine rules

These are settled decisions; each exists to stop a later accident.

1. **`will-run` at plan time is an upper bound.** If an action's inputs were unknown during planning, its key is computed at apply time and may hit the cache then. Apply reports what actually happened (`NodeResult.Cached`). A plan can predict more work than the apply performs, never less.
2. **Unknown poisons the whole value and the whole node, not a field.** Interpolating an Unknown into a longer string makes that string Unknown. A resource node with any Unknown value anywhere in its config is `known-after-apply`. Less precise than Terraform, but simple and correct.
3. **Hash only what the node references.** The key is `sha256(canonicalJSON{type, typeVersion, resolvedConfig})` — `resolvedConfig` already embeds referenced upstream values. Hashing all of `upstreamOutputs` would let a `needs`-only edge or an unrelated output invalidate the cache for no reason.
4. **Cache writes happen only after a successful `Run`.** A failed action never leaves an entry behind.
5. **`validate` means schema plus Compile.** Types, declared outputs, and cycles only surface in Compile, so `afon validate` runs it with the registry populated explicitly in `cmd`. It never touches a driver.
6. **The fake driver has its own mutex; `Apply` is atomic per call.** Parallel resource nodes call it concurrently: build the new state in memory, write the file once with temp-and-rename. A failure midway leaves the old file untouched. Two processes running at once are serialized by a file lock beside the state (`.afon/lock`): the loser is refused with `another apply is in progress: target lock is held`.
7. **`Object.Data` is normalized exactly like hashing input.** Diffs compare canonical forms, so `1` vs `1.0` and map ordering can never produce phantom updates.

### Reference grammar (`${...}`)

- Node IDs and output names exclude dots, so `${a.b}` is unambiguous: `a` is the node, `b` is the output.
- A **whole-string** reference (`${image.ref}` as the entire scalar) keeps the referenced value's type — object, number, bool.
- **Interpolation** inside a longer string (`"repo/${src.sha}"`) always yields a string.
- References nest inside maps and lists; each one adds a DAG edge.
- `$${` escapes a literal `${`.
- `${secret.NAME}` and `${env.NAME}` parse, but a node that needs one is an error in Phase 2 (resolved at apply time, Phase 3+).

## 2. ClusterProfile schema (`afon.dev/probe/v1`)

The profile is **facts only**: "ingress classes: traefik (default)", never "routing is fine". Judgments belong in a separate `pkg/checks` layer that consumes saved profiles. Implemented in `pkg/probe`.

```go
type ClusterProfile struct {
    SchemaVersion string        // "afon.dev/probe/v1"
    GeneratedAt   time.Time     // UTC
    DurationMs    int64
    Identity      Identity      // kubeContext, clusterName, server, clusterUID,
                                // flavor{name, versionSuffix, providerID, hints, environment}
    Version       VersionInfo   // server version, client-go version, minorDelta, withinSkewWindow
    Discovery     DiscoveryInfo // group/resource counts + capabilities (traefik, gatewayAPI,
                                // certManager, argoCD, flux, kyverno, metricsServer, ...)
    Health        HealthInfo    // ready, failed readyz checks, CoreDNS, kube-system components
    Nodes         NodesInfo     // per node facts + capacity, requested, schedulingHeadroom
    Access        AccessInfo    // SSRR rules + 32 curated SSAR checks for the target namespace
    Namespace     NamespaceInfo // exists, phase, PSA labels, quotas, limit ranges
    Networking    NetworkingInfo// ingressClasses, gatewayAPI, networkPolicies, cniHints
    Storage       StorageInfo   // storageClasses, PVs, PVCs
    Sections      map[string]SectionStatus
    Errors        []ProbeError
}
// Planned optional sections (pointers, nil when the component is absent):
// TLS (cert-manager issuers), GitOps (Argo CD/Flux scope), Registry, ControlPlaneCerts, Policy.
```

Conventions that every consumer relies on:

- **Section status:** `ok | partial | denied | unavailable`, classified once in the composer from the probe's errors (forbidden → denied, not found or no kind match → unavailable, mixed results → partial).
- **`[]` vs. `null`:** an empty list means "probed, found none". Null or absent means "not probed". Optional components are nil when not installed.
- **`ProbeError`:** `{section, resource, reason, code}`, never a bare string.
- **Namespace-scoped by default.** Cluster-wide listing is opt-in. The one exception is the cluster-wide pod list used for requested-vs-allocatable, which degrades to `partial` if denied.
- **`schedulingHeadroom` is allocatable minus pod requests.** It is not usage.
- **Safe to save:** labels and annotations are allowlisted, `k3s.io/node-args` and `node-env` are never emitted, and `--redact` masks identifiers and addresses.

## 3. Release record (`afon.release/v1`)

One immutable record per apply attempt, stored as a Secret in the target namespace (the approach Helm uses).

```
name:   afon.release.<flow>.v<N>
labels: afon.dev/release-flow, afon.dev/release-seq
data:   release = base64(JSON(Record))
```

```go
type Record struct {
    APIVersion       string            // afon.release/v1
    Flow             string
    Sequence         int               // monotonic per flow, never reused
    Status           Status            // pending | succeeded | failed | rolledback
    Trigger          Trigger           // manual | rollback (auto is reserved, never emitted in v1)
    Targets          []string          // deploy targets touched (resolved context for k8s); omitempty
    PreviousSequence int               // the sequence before this one (omitempty)
    RolledBackTo     int               // rollback target K; 0 on non-rollback records (omitempty)
    StartedAt        time.Time
    FinishedAt       time.Time         // zero while pending
    Manifests        []ManifestStream  // per resource node: {node, yaml} exactly as applied
    Inventory        []InventoryObject // {group, version, kind, namespace, name, node, uid, hash}
    Error            string            // failure text on failed records (omitempty)
}
```

Rules:

- **Append-only.** A rollback writes sequence N+1 with `rolledBackTo: K`. Nothing is overwritten.
- **Concurrency is a lock, not a record.** Each target has a Lease named `afon-lock` in its namespace (the fake driver locks a file beside its state): applies serialize on it, a fresh holder (< D/3 into its 30s lease) is refused with a "wait" error, a mid-life holder is polled until it releases or the lease expires (then taken over automatically), and a crashed holder never blocks — its lease lapses ~30s after the last renewal. **`pending` is written before apply starts** and is purely the crash marker: the next run's `Start` promotes any leftover pending record to `failed` (`interrupted: pending since … (run never finalized)`) before reserving its own sequence. Records refuse nothing.
- **Inventory drives pruning.** Delete only recorded objects the flow no longer desires; every candidate is verified live (exists, owned by the same flow/node) before it is deleted, so label matching alone never removes a foreign object. Recorded objects of kinds no node desires are covered too — the kind-removal case label listing cannot see (design §5.4). `--no-prune` disables both halves.
- **Failed runs still inventory what they applied.** The inventory claims live ownership: a record promoted after a wait failure still names the objects that reached the cluster, so a later rollback can prune them (without this, a broken rollout's Deployment would survive its own rollback). Manifest streams stay success-only — a failed release is never a rollback target (`Restorable`).
- **Never stored:** secret values, kubeconfig contents, tokens, registry credentials, or the full profile.
- **Limits:** a Secret holds at most 1 MiB, so the payload is small JSON (base64 in the Secret data), failures are loud, and old records are pruned (default keep 10). A later `Backend` implementation can store releases elsewhere.

**Reading records.** `afon history` lists them newest-first; `afon status` diffs the last successful record's inventory against live state (missing / recreated / changed / extra) and reports a newer failed/pending attempt as one extra line (`--latest` restores newest-record anchoring); all three record commands refuse a non-k8s driver with a fixed message instead of showing a misleading empty result.

**Rollback** re-applies release K's recorded manifest streams (dry-run plan first, replayed as resource nodes under their recorded node ids), prunes by inventory, and writes a new revision. It does **not** undo database migrations, volume contents, CRD schema changes, or effects outside the cluster, and the rollback plan says so. Manual rollback prompts for deletes like apply; the automatic path (`onFailure: rollback`, below) skips the prompt and announces itself on stderr. Both use the same `Rollback` path.

## 4. Flow YAML schema (`afon.dev/flow/v1`)

```yaml
apiVersion: afon.dev/flow/v1
kind: Flow
metadata:
  name: hello
spec:
  target:
    context: k3d-dev
    namespace: hello
  nodes:
    - id: image
      type: image-ref
      config: { ref: docker.io/library/nginx:1.27 }
    - id: manifests
      type: k8s-manifests
      config:
        paths: [./deploy]
        images: { app: ${image.ref} }
    - id: apply
      type: k8s-apply
      config:
        manifests: ${manifests.rendered}
      onFailure: rollback
```

(Wait is not a per-node key: `k8s-apply` accepts only `manifests`. Readiness waiting is engine-level — `--wait-timeout` / `--no-wait`, see section 5. `onFailure: rollback` arms the automatic rollback of the previous release when this node fails — see section 3.)

```go
type Node struct {
    ID        string         `yaml:"id"`
    Type      string         `yaml:"type"`
    Needs     []string       `yaml:"needs,omitempty"`     // only for ordering with no data dependency
    Config    map[string]any `yaml:"config,omitempty"`
    OnFailure string         `yaml:"onFailure,omitempty"` // "halt" (default) | "rollback"
}
```

- **References:** `${nodeID.outputName}`. Each reference adds a DAG edge. Node types declare their output names, so unknown nodes, unknown outputs, and cycles are errors at `validate` time, with line numbers.
- **Reserved now, implemented later:** `${secret.NAME}` and `${env.NAME}`, resolved at apply time.
- **Rendering is separate from applying.** `k8s-manifests` renders (Kustomize and Helm become other renderers) and `k8s-apply` applies. Image override is by container name, not YAML templating.
- **Ownership:** a flow owns the objects it labels. The plan refuses to touch objects owned by another flow.

## 5. Apply safeguards

These decisions landed with the apply-safeguard stage; each exists to stop a specific accident.

1. **Readiness waiting is driver-reported, engine-gated.** The engine decides *whether* to wait (`ExecutorOptions.Wait` / `WaitTimeout`, fed by the `--wait-timeout` and `--no-wait` flags); the driver reports *when* objects are ready through the additive `driver.Waiter` interface. `timeout <= 0` means no deadline — the context bounds the wait (kubectl semantics). The engine waits only for objects its own create/update diffs produced, and a wait failure fails the node (`wait: …`) before any release could be marked deployed. Unknown kinds are skipped, an object that disappears during the wait is an error, and a `Failed` Job fails immediately with its condition message.
2. **The delete prompt counts objects, not plan entries.** `Plan.DeleteObjectCount()` walks every entry's `OpDelete` diffs; the plan summary counts entries by status. One resource node whose worst op is delete contributes 1 entry regardless of batch size, so reading the summary would undercount — in the worst case telling the operator "1 object" while two die. The prompt and the non-TTY refusal both use the object count.
3. **The prompt only covers plan-visible deletes.** A chain that becomes destructive only after an upstream action runs (known-after-apply) can delete unprompted. Materialized flows — where `render` freezes every input before `plan` — give the prompt full coverage; that is the recommended shape for destructive changes.
4. **Kind-removal orphans are pruned by inventory.** Label prune lists only kinds present in the desired set (label-scoped LIST per GVR): a Service whose kind vanishes entirely from the flow is never listed that way. The release record's inventory names every object the flow last owned, and plan plus apply delete recorded objects the flow no longer desires after verifying each is still live and owned — closing the gap the desired-set listing can never see. `--no-prune` disables both halves, and a record-read failure during apply degrades to a warning (prune is best-effort; apply never depends on record-keeping). **Known limitation:** the sweep runs per node — deleting an entire resource node from the flow orphans its recorded objects, because no node remains to run its prune (an empty `manifests` cannot express it either; validation rejects it), so a flow-level inventory sweep is the planned fix.
5. **Three count bases, each labeled.** Plan text entry suffix `N changes` (non-none diff count — honest for mixed create/delete batches; an `OpNone` diff is a checked-and-unchanged object, not a change, so `[none, delete]` reads `1 change`), summary footer `N delete entry` (entry count; only the delete token carries the ` entry` suffix because it is the safety-relevant count — other tokens remain bare entry counts by design), prompt `N object(s)` (actual OpDelete objects). Three bases, three labels, no number reused for two meanings.
6. **Header vs banner — both exist on purpose.** Text mode prints a header on stdout after planning (`driver: k8s context: … namespace: … force: … prune: …`); a one-line banner on stderr prints after config parsing but *before* connecting. The banner is the only context signal in `-o json` mode (the header is text-only; Plan JSON carries no target) and when discovery fails (the header never prints). Known limitation: the header's k8s form is verified by unit test (`TestPrintPlanHeader`) and live demo only — hermetic end-to-end verification needs a fake discovery path, deferred.
7. **`render --check` is an exit-code contract.** Stale/edited/missing files → exit 1 with `render --check: N file(s) not up to date`; stdout keeps printing the would-be content (the `terraform fmt -check` style), so a CI log shows the diff that was refused.

## 6. Image-build node (Stage 7)

`git-source` checks out a resolved commit; `image-build` runs a full Dockerfile build in a throwaway Kubernetes Job and outputs the pushed content digest (`digest`, `ref` — deploys consume `image@sha256:…`, never a tag). The git checkout runs as the init container; the kaniko container writes `sha256:<hex>` to `/dev/termination-log`, which the node parses (`^sha256:[0-9a-f]{64}$`; on failure the empty log falls back to the tail of kaniko's output via `terminationMessagePolicy: FallbackToLogsOnError`). The Job is always deleted after the run — `ttlSecondsAfterFinished: 600` is the leak net only if the afon process dies first. Cache inputs are exactly `{sha, image, dockerfile, context, target, platform, sorted args}`; repo location, secret names, namespace, resources and timeout are deliberately excluded (design §1). **Registry pre-check:** on a cache miss (fresh clone, cleared local cache, a crashed run that pushed but never recorded) an anonymous Registry API probe asks whether `<image>:<sha>` already carries this exact build — kaniko stamps `--label afon.dev/build-config=<hex(sha256(cacheKey))>` on every push, and the probe (manifest → config blob, Bearer token dance supported, **no credentials ever read**) skips the Job when the label matches. Every doubt — missing tag, Basic auth wall, index manifest, network trouble, absent/mismatched label — falls through to the build; the probe is bounded to 10s so a hung registry can only delay, never block, the apply.

### Builder: kaniko, not BuildKit

- **Pin:** `ghcr.io/osscontainertools/kaniko:v1.29.0@sha256:0c0b6c02991bba44090fad918ae177d193e1bd3fd0ccc643e7cc1f9f1a5a373d` — tag + digest locked in code. Full image, not `slim`: the slim variant drops GCR/ECR/ACR auth and the gs/s3/azure/git build contexts. v1.29.0 is the release that graduates the cache-lookahead flags; on unchanged builds the community fork measures 9.9s vs BuildKit 6.1s and Google's last kaniko 45.6s ([OSSCT-2026-001 — kaniko and BuildKit: 8 years later](https://osscontainertools.org/blog/kaniko-vs-buildkit-2026/)).
- **Why the pivot (evidence):** live rounds on k3d-dev (k3s v1.35.5+k3s1, 2026-11-14) found the only working BuildKit posture was PSA `privileged` + seccomp `Unconfined` + `allowPrivilegeEscalation: true` + `drop: [ALL]` with `add: [SETUID, SETGID]` — round 7 of 7, each earlier round failing at exactly one of those points (rootlesskit's `newuidmap` exec needs the caps and the unconfined profile). Kaniko needs none of it: no daemon, no user namespace, no rootlesskit, so the build namespace sits at PSA **baseline** instead of privileged. The BuildKit rounds are recorded here as the justification, not as the configuration.
- **Pod posture (verified live, baseline namespace, 2026-11-15):** build container `runAsUser: 0`, `runAsNonRoot: false`, `allowPrivilegeEscalation: false`, `capabilities: {drop: [ALL], add: [CHOWN, DAC_OVERRIDE, FOWNER]}`, pod seccomp `RuntimeDefault` (`FOWNER` for kaniko's `O_NOATIME` opens of the uid-1000 git checkout; `DAC_OVERRIDE` to unlink the 0555 Go module cache during filesystem cleanup). `readOnlyRootFilesystem` is deliberately unset — kaniko unpacks the base image into its own rootfs (documented baseline relaxation). The git init container stays non-root (`runAsUser: 1000`, drop ALL).
- **Namespace:** `afon-build` by default (`namespace` config overrides). Apply and rollback create a missing target namespace only with the opt-in `--create-namespace` flag, before any record or object is written — the build namespace plain but for the PSA baseline labels it needs (`pod-security.kubernetes.io/enforce/audit/warn: baseline`), the flow's target namespace completely plain (labels are the operator's to set). Existing namespaces are never modified; a forbidden create is a directive (`create it manually: kubectl create namespace …`), and plan/validate/status/history never create anything (they stay side-effect-free; plan still fails fast on a missing target namespace with `create it before applying`, and without the flag apply refuses the same way, naming both the kubectl command and `--create-namespace`). A PSA refusal on a Job surfaces as a Job admission error and the runner's hint names the labels to add.
- **Kaniko's own layer cache is not configured** in Stage 7 (`--cache`/`--cache-repo` omitted): afon's action cache is the primary — a miss runs a fresh build. Layer caching is a later optimization.

### Flags (verified against v1.29.0 `--help`)

`--context=dir:///workspace`, `--context-sub-path=<context>` (omitted when context is `.`), `--dockerfile=<path relative to the (sub)context>` (verified live: `--context-sub-path=app --dockerfile=sub/Dockerfile` resolves under `app/`), `--destination=<image>:<git-sha>` (always passed — v1.29.0 validates `KANIKO_NO_PUSH` against it), `--digest-file=/dev/termination-log` (writes `sha256:<hex>` even under `--no-push`; on a real push it is the pushed digest), `--label=afon.dev.build-config=<hex>` (verified live in v1.29.0 `--help` as `--label multi-arg type`; stamps the content key the registry pre-check reads back), `--target`, `--custom-platform` (kaniko has no `--platform` flag), `--build-arg=K=V` sorted. No shell: the container's `Command` is nil and the image entrypoint `/kaniko/executor` receives the flags as argv — no injection surface; `shQuote` remains only for the git-init script.

### Secrets and RBAC

- **Registry credentials:** a `kubernetes.io/dockerconfigjson` Secret in the BUILD namespace, mounted with an explicit items projection (`key: .dockerconfigjson → path: config.json`) into the image's own `DOCKER_CONFIG` dir (`/kaniko/.docker`). A wrong-shaped Secret fails as a `FailedMount` event. Afon never gets, lists, or creates Secrets from the build runner.
- **Git credentials (optional):** Secret key `credential` (v1 = HTTPS PAT; SSH deferred to `afon secret set-git`), mounted read-only into the init container only.
- **Job RBAC the runner needs:** `jobs` create/get/list/watch/delete, `pods` get/list/watch, `events` list/watch. **No Secret verbs** — the runner never reads Secrets (release records flow through the driver backend, a different client).

### Stage 8 candidate: `afon secret`

`afon secret` (set-registry, list; masked prompt + `--password-stdin`) — pending approval of `x/term`. Notes: the docker.io auth key is probably `https://index.docker.io/v1/`; a Secret's type is not in ObjectMeta, so metadata-only type checks are impossible; created Secrets get a label distinct from the Job label so sweeps never match them; `set-git` and app secrets come after registry works; wording must stay honest — base64 is encoding not encryption, RBAC decides who can read, at-rest encryption is the cluster's business.

## 7. Open questions

1. ~~Name and schema group~~ — **resolved:** `afon`, schema group `afon.dev`, flow `afon.dev/flow/v1`.
2. Hooks (migrations that must finish before a Deployment): excluded from v1, with `needs` as the likely mechanism.
3. Release storage: in-cluster Secrets now. Revisit an external backend if cluster loss matters.
4. ~~Where the engine/driver boundary sits for readiness~~ — **resolved:** the engine owns the gate policy (`ExecutorOptions.Wait`), the driver reports status (`driver.Waiter`).
