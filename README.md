<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/images/logo-dark.svg">
    <img src="assets/images/logo.svg" alt="Afon logo" width="120">
  </picture>
</p>

<h1 align="center">Afon</h1>

<p align="center">
  <b>Plan, apply, render, and roll back Kubernetes changes from one flow file.</b><br>
  Local-first CLI with release records. Git to running deployment.
</p>

<p align="center">
  <img alt="License" src="https://img.shields.io/badge/license-Apache%202.0-blue">
  <img alt="Status" src="https://img.shields.io/badge/status-early%20learning%20project-orange">
  <img alt="Built with Go" src="https://img.shields.io/badge/built%20with-Go-00ADD8">
</p>

<p align="center">
  <a href="#why-afon">Why Afon</a> ·
  <a href="#status">Status</a> ·
  <a href="docs/index.md">Docs</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="#features">Features</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="#comparison">Comparison</a> ·
  <a href="#license">License</a>
</p>

---

Afon is a local-first CLI for Kubernetes delivery: one `flow.yaml` declares your pipeline, `plan` shows the diff without mutating anything, `apply` executes with readiness waits and release records, and `rollback` replays what actually landed.

It probes the cluster it points at (permissions, ingress classes, API surface) and warns before anything is applied. A visual UI, plugin runtime, and scanner nodes are **not built yet** — see [Status](#status).

> [!NOTE]
> **Early, learning project.** `inspect`, the flow engine, the Kubernetes driver, release records with rollback, and the `git-source` / `image-build` pipeline nodes exist today. The plugin runtime and web UI do not. See [Status](#status).

## Why Afon

Afon was born out of a desire to deeply understand the internals of Kubernetes delivery systems, Go concurrency mechanics, and low-level resource streaming via the Kubernetes API. It takes a distinct approach to combat DevOps toolchain fatigue:

| Principle | What it means |
|---|---|
| **Inspect before you change** | `afon inspect` builds a read-only cluster profile (32 permission checks, ingress classes, headroom numbers). `plan` runs two advisory pre-flight checks against the live cluster and warns before `apply`; `--strict` turns those warnings into exit 1. Plan does **not** yet adapt to cluster capacity. |
| **One flow file, seven node types** | `git-source`, `image-build`, `image-ref`, `fake-object`, `k8s-manifests`, `app-manifests`, `k8s-apply` — registered in the binary, configs validated strictly. No plugin runtime yet. |
| **Local-first** | Everything runs from your terminal: a fake driver (no cluster, no network) or `--driver k8s` against a real one. No server, no agent, no portal. |
| **Fail before you mutate** | `plan` is read-only by construction: server-side dry-run diffs, advisory access/ingress warnings, and an explicit delete prompt on `apply` before anything is touched. |

## Status

| Area | State |
|---|---|
| `afon inspect` (cluster profiling engine) | ✅ Implemented |
| `flow.yaml` parser, validation layer and DAG engine | ✅ Implemented (no cluster: `validate`, `plan`, `apply` on a fake driver) |
| Manifest rendering (`afon render`, `--check`) | ✅ Implemented |
| Kubernetes driver: SSA plan/apply, owner-scoped prune, readiness waiter, delete prompt, plan header | ✅ Implemented (kind verified in CI; k3d used locally; k3s untested) |
| Release records and health-gated rollback (`history` / `status` / `rollback`) | ✅ Implemented (k8s driver only — the default `fake` driver has no records) |
| Pipeline nodes: `git-source`, `image-build` (kaniko Jobs under PSA baseline) | ✅ Implemented (`trivy-scan` and Helm do not exist yet) |
| Language-agnostic plugin and extension runtime | 🗓️ Not started |
| Web UI and real-time topology map (`afon ui`) | 🗓️ Not started |
| Multi-cluster aggregated control plane agent | 🗓️ Not started |

## Quick start

Try the example in [`examples/hello-app`](examples/hello-app) against a local k3d, kind or k3s cluster. Its image is a placeholder — swap in one you can pull (e.g. `nginx:1.27-alpine`) first. The full gallery of placeholder-based flows (all node types) lives in [`examples/README.md`](examples/README.md).

```bash
# 1. See what your cluster looks like (read-only)
afon inspect

# 2. Render, preview, and apply the example
afon render -f examples/hello-app/flow.yaml
afon plan   -f examples/hello-app/flow.yaml --driver k8s --context k3d-dev
afon apply  -f examples/hello-app/flow.yaml --driver k8s --context k3d-dev

# 3. Check what was released, and roll back if needed
afon history  -f examples/hello-app/flow.yaml --driver k8s --context k3d-dev
afon rollback -f examples/hello-app/flow.yaml --driver k8s --context k3d-dev
```

No cluster handy? The flow engine also runs against a fake driver. See [Flow engine](#flow-engine-no-cluster).

## Features

### Cluster inspection

`afon inspect` is read-only. It connects using your active kubeconfig, builds a structured **cluster profile** of facts, and prints a text summary or raw JSON.

```bash
afon inspect                 # text summary for the current context
afon inspect -n my-app       # target a specific namespace
afon inspect -o json         # full profile as JSON
afon inspect --full          # include raw /readyz endpoints and full API lists
afon inspect --redact        # scrub server URLs, UIDs, node names, and IPs
```

<details>
<summary><b>What the profile contains</b></summary>

<br>

| Section | Facts |
|---|---|
| `identity` | Context, server, cluster UID, flavor (distribution, version suffix, provider ID), environment (for example k3d) |
| `version` | Server version, client-go version, minor-version skew |
| `discovery` | API groups and resource counts, plus detected capabilities (Traefik, Gateway API, cert-manager, Argo CD, Flux, Kyverno, metrics-server, and others) |
| `health` | `/readyz` result, CoreDNS readiness, `kube-system` workload readiness |
| `nodes` | Per node: capacity, allocatable, conditions, taints, labels, runtime, pod CIDRs. Cluster and per-node requested resources and **scheduling headroom** |
| `access` | Full rules for the target namespace, plus 32 curated permission checks for what a deploy pipeline needs (apply, prune, wait, release records, logs) |
| `namespace` | Existence, phase, labels (including Pod Security), quotas, limit ranges |
| `networking` | Ingress classes (and which is default), Gateway API classes, gateways and routes, network policies, CNI hints |
| `storage` | Storage classes (and default), PVs, PVCs |
| `sections` | A status for every section: `ok`, `partial`, `denied`, or `unavailable` |

</details>

<details>
<summary><b>Design principles of the profile</b></summary>

<br>

- **Facts only:** The profile records concrete parameters (for example, "ingress classes: traefik (default)"). It never makes subjective judgments; evaluation and rule checking belong to higher validation layers.
- **Structured failure:** Every cluster section has an isolated state, and errors are mapped as structured `ProbeError` signatures. "No ingress controller found" and "unauthorized to read ingress controller" are distinct outcomes.
- **`[]` versus `null`:** An empty list means a resource was verified but none exist. A null value means that area was skipped or not probed.
- **Per-namespace by default:** Cluster-wide exploration is opt-in, which keeps pipelines fast and respects namespace boundaries.
- **Scheduling headroom is not usage:** Headroom is allocatable capacity minus existing pod requests. It shows what size workload can realistically be scheduled next, not current RAM/CPU consumption.
- **Safe to share:** Labels and annotations pass through an explicit allowlist, timestamps use UTC, and `--redact` strips network identifiers, IPs, and host names.

</details>

### Flow engine (no cluster)

The flow pipeline runs end to end against a **fake driver**: no Docker, no cluster. State (action cache and fake objects) lives in `.afon/` next to the flow file, so reruns across processes are real no-ops.

```bash
afon validate -f flow.yaml   # parse + compile: types, references, cycles
afon plan     -f flow.yaml   # read-only preview: cached/file/will-run, create/update/delete/none
afon apply    -f flow.yaml   # re-plan, then execute; banner confirms no cluster is touched
```

```bash
afon plan  -f flow.yaml --parallelism 8   # cap concurrent nodes (default 4)
afon apply -f flow.yaml --state-dir /s    # override state location (default: flow file's dir)
afon plan  -f flow.yaml -o json           # machine-readable plan
```

| Kind | Plan statuses |
|---|---|
| Actions | `cached`, `file` (materialized `out:` written by `render`), `will-run` |
| Resources | `create`, `update`, `delete`, `none`, `known-after-apply` (an upstream action's outputs don't exist yet) |

A plan's `will-run` is an upper bound. Apply reports what actually happened, with a per-node detail: `succeeded (cached)`, `succeeded (created ConfigMap/hello)`, or `succeeded (no changes)`.

### Kubernetes: render → plan → apply

The same engine drives a real cluster through the Kubernetes driver.

```bash
afon render -f examples/hello-app/flow.yaml          # materialize generated.yaml (provenance header)
afon render -f examples/hello-app/flow.yaml --check  # exit 1 if stale; prints the would-be content
afon plan   -f examples/hello-app/flow.yaml --driver k8s --context k3d-dev
afon apply  -f examples/hello-app/flow.yaml --driver k8s --context k3d-dev
```

**Before your first apply:**

- **Plan is read-only.** It uses server-side dry-run classification plus a label-scoped LIST for pruning (owner labels `afon.dev/flow` / `afon.dev/node`). Objects owned by another flow are refused, never adopted. The previous release's inventory covers the rest: objects the flow no longer owns, including a kind removed entirely, are deleted after a live read confirms them. Disable both halves with `--no-prune`.
- **Deletes ask first.** If the plan contains deletes, apply prompts `plan deletes N object(s); apply these changes? [y/N]`. Non-interactive stdin (pipes, CI) refuses instead of guessing; pass `--yes` to proceed (`--auto-approve` is a hidden alias).
- **The prompt covers plan-visible deletes only.** A node whose config is unknown until an upstream action runs (`known-after-apply`) can delete objects the prompt never showed. Run `afon render` first — a materialized flow freezes every input before plan, which gives the prompt full coverage and is the recommended shape for destructive changes.
- **Non-local clusters ask first.** `apply`/`rollback` against a context whose server is neither localhost nor RFC1918 prompt (TTY) or refuse (CI), naming the context and server; pass `--yes`, or trust the context in `~/.afon/trusted-contexts`. `plan` only warns. See [Security model](docs/concepts/security-model.md).
- **Apply waits for readiness** for Deployment/StatefulSet/DaemonSet rollouts, Job completion, and Pod containers. The default timeout is 5m (`--wait-timeout`); `0` means no deadline (the context bounds it); `--no-wait` skips.
- **Namespace** comes from `spec.target.namespace` in the flow (required for the k8s driver). Set the context with `spec.target.context` **or** `--context`; if both are set they must agree (Afon errors rather than guessing), and for the k8s driver one of them is required — the kubeconfig's current context is never used implicitly. A missing target namespace fails apply unless you pass `--create-namespace` (or `rollback --create-namespace`), which creates it plain (no labels) before writing anything — without the flag the refusal names the `kubectl create namespace` remedy. The build namespace `afon-build` is created on demand when an image-build Job runs, with the PSA baseline labels kaniko needs; existing namespaces are never modified, and plan/validate/status/history never create anything.

<details>
<summary><b>Output details: plan header and stderr banner</b></summary>

<br>

Text mode prints a header on stdout after planning:

```
driver: k8s context: … namespace: … force: off prune: on
```

A one-line banner on stderr (`k8s driver: context=… namespace=…`) prints earlier, *before* connecting. It is the only context signal in `-o json` mode and when discovery fails, so both exist on purpose.

</details>

### Release records and rollback

Every apply writes an immutable release record (`afon.release.<flow>.v<N>`, a Secret in the target namespace, last 10 kept). Records need the k8s driver; other drivers refuse with `release records require the k8s driver (pass --driver k8s --context ...)`.

```bash
afon history  -f flow.yaml --driver k8s --context k3d-dev   # newest-first: SEQ STATUS TRIGGER AGE OBJECTS
afon status   -f flow.yaml --driver k8s --context k3d-dev   # last successful release vs live: missing / recreated / changed / extra
afon rollback -f flow.yaml --driver k8s --context k3d-dev   # prompt-confirm replays the previous release; --to K picks one
```

- **`status`** diffs the last successful release's inventory against live objects; a newer failed or pending attempt appears as one `newest attempt` line (pass `--latest` to anchor on the newest record instead). A history that never succeeded prints an info line.
- **`rollback --to K`** dry-runs first, replays K's recorded manifest streams as resource nodes (prompt-confirm for deletes, like apply), and appends a new record (`trigger: rollback`). Nothing is overwritten. `--to 0` (default) picks the newest restorable release before the latest.
- **Automatic rollback:** a node with `onFailure: rollback` arms it. When any node fails (a readiness wait fails the node too), the previous release is restored automatically with a `rolling back to release K` notice on stderr, no prompt, and a new record (`trigger: auto`).
- **Concurrent applies:** a per-target lock (a Lease named `afon-lock` in the target namespace) serializes applies — a second apply is refused with `another apply is in progress`; a crashed holder's lease expires within ~30s, so the next apply takes over automatically. The crashed run's leftover `pending` record is promoted to `failed` (`interrupted: pending since …`) by that next run.

> [!WARNING]
> Rollback restores recorded manifests only. It does not cover database migrations, volume contents, CRD schema changes, or anything outside the cluster (see design.md §3).

## Architecture

> What ships today; see [Status](#status) for what does not.

### Core engine

```
flow.yaml → validate → plan → apply → wait ready → release record → (onFailure: rollback)
              │          │       │
              │          │       └─ concurrent execution via Go DAG channels
              │          └─ server-side dry-run diffing & advisory pre-flight checks
              └─ strict schema checks, input/output validation, and cycle detection
```

A **flow** is a collection of modular **nodes** with execution dependencies. Nodes come in two types:

| Node type | Role | Examples |
|---|---|---|
| **Action** | Executes commands and produces outputs. Content-addressed: if explicit inputs are unchanged, Afon flags the node `CACHED` and skips it. On a cache miss, `image-build` also probes the registry anonymously — if `<image>:<git-sha>` already carries this build's config label, the Job (and the push) is skipped. | `git-source`, `image-build`, `image-ref` |
| **Resource** | Represents desired cluster state. Diffs against live infrastructure using the API server's native server-side dry-run. | `k8s-apply`, `fake-object` |

Action outputs feed Resource configuration (for example, matching a container build digest to a manifest), keeping deployments locked to explicit hashes.

### Flow file (`flow.yaml`)

The example below is [`examples/hello-app/flow.yaml`](examples/hello-app/flow.yaml), unchanged:

```yaml
apiVersion: afon.dev/flow/v1
kind: Flow
metadata:
  name: hello-app
spec:
  target:
    namespace: hello-app
  nodes:
    - id: app
      type: app-manifests
      config:
        name: hello
        image: registry.example.com/your-org/hello:1.0.0  # placeholder — swap in an image you can pull
        port: 8080
        out: generated.yaml
    - id: deploy
      type: k8s-apply
      config:
        manifests: ${app.rendered}
```

## Comparison

| Compared to | The difference |
|---|---|
| **Local task engines** (Dagger, Earthly) | Great at container isolation and local builds, but without native cluster awareness, live target validation, or deployment lifecycle tracking. |
| **GitOps controllers** (ArgoCD, Flux) | These run inside clusters and are heavy to run locally. Afon is lightweight and CLI-first: plan and apply from your machine, with release records you can roll back. |
| **Developer platforms** (Backstage, Port) | Instead of a heavy portal, Afon is a single binary with a CLI-first workflow — no control plane to run. |

## License

Copyright 2026 MRGHOSJ. Licensed under the [Apache License, Version 2.0](LICENSE).

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an "AS IS" BASIS, without warranties or conditions of any kind. See [LICENSE](LICENSE) for the full text and limitations.
