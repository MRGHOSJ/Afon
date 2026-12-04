# Plans

`afon plan` answers one question: **what would `apply` do?** — without
executing anything.

## Plan statuses

### Action nodes

| Status | Meaning |
|---|---|
| `will-run` | Cache miss — the node will execute on apply. |
| `cached` | Cache hit — inputs unchanged; apply will skip it. |
| `file` | Materialized node (`out:` set): plan read the rendered file from disk (written by `afon render`). Plan never re-renders — a missing file is an error naming `render`. |
| `will-run (inputs unknown until "src" runs)` | The node depends on an action that hasn't been resolved yet (plan doesn't execute actions, so downstream cache keys can't be computed until apply runs them). |

### Resource nodes

| Status | Meaning |
|---|---|
| `create` | The object doesn't exist live. |
| `update` | It exists and the desired form differs. |
| `delete` | It exists live but is no longer in the flow (prune candidate) — apply will prompt before deleting. |
| `none` | Live already matches desired. |
| `known-after-apply` | The desired form can't be computed yet (depends on an unresolved action output, e.g. a digest that `image-build` will produce). |

Example:

```
plan for "transit-demo" (demo/transit-backend/flow.yaml)
  src              action   will-run           key=10ec92f0cfdc
  build            action   will-run           (inputs unknown until "src" runs)
  web              action   will-run           (inputs unknown until "build" runs)
  deploy           resource known-after-apply  (config unknown until "web" runs)
summary: 3 will-run, 1 known-after-apply
```

## The plan header

```
driver: k8s context: k3d-dev namespace: afon-demo force: off prune: on
```

- **driver** comes from `--driver` (never from the flow file).
- **context / namespace** — where the plan would run.
- **force** — `--force-conflicts` (take field ownership on SSA conflicts).
- **prune** — on by default; `--no-prune` disables deleting objects that
  were removed from the flow.

## What plan does and does not do

| Does | Does not |
|---|---|
| Parse + compile the flow (`validate` is a subset) | Execute any action node |
| Compute cache keys (may call `git ls-remote` for `git-source`) | Create namespaces, objects, or records |
| Server-side dry-run against the cluster (k8s driver) | Write to `.afon/cache` — **wait**: plan *reads* cache; a cache miss at plan does not execute |
| Diff owned objects, list prune candidates | Prompt for anything (prompts are apply-only) |

**Plan is side-effect-free by construction**: only action `Run` has side
effects, and plan never calls it. Its network activity is reads: cache-key
input resolution (`git ls-remote`) and, with `--driver k8s`, the
pre-flight check probes below.

## Pre-flight checks (k8s driver)

Plan and apply probe the cluster for a small subset of sections
(`access` + `networking`) and turn the facts into findings:

- **patch denied** — server-side apply needs the `patch` verb on every
  kind the flow creates or keeps; a denied SSAR lists every affected
  kind in one warning instead of failing halfway through apply.
- **ingress without a class** — the flow creates `Ingress` objects but
  the cluster has no `IngressClass` (no controller installed), or an
  unclassified Ingress when no class is marked default: routing that
  would never serve traffic.

Findings render after the summary as a `warnings:` block:

```
summary: 1 create
warnings:
  warning: networking: flow creates Ingress objects but the cluster has no IngressClass — install an ingress controller first
```

Under `-o json` the warnings ride in the plan document (`warnings`
field) — and, on `apply`, as stderr `warning:` lines. Checks are
advisory: a probe failure skips them with a warning rather than
failing the plan. **`--strict`** (plan and apply) turns any warning
into a non-zero exit — apply refuses *before* the delete prompt, so a
strict CI gate never touches the cluster. The fake driver runs no
checks (no cluster to ask).

## Network failures degrade, they don't fail

`git-source` resolves refs at plan time. If the host is unreachable, plan
reports the node as `will-run` **with the reason** instead of erroring —
plan must stay usable offline. At apply time the same failure *does* fail
the node (execution needs the answer). This asymmetry is deliberate.

## Plan vs apply's internal plan

`apply` re-plans before executing — a plan is a preview, not a contract.
Consequences worth knowing:

- Things may differ between your `plan` and the `apply` that follows
  (someone else changed the cluster; a ref moved).
- `plan` against a **missing namespace** fails fast with
  `create it before applying` — plan never creates. `apply` refuses the
  same way by default; **`apply --create-namespace`** (or
  `rollback --create-namespace`) creates the target namespace first (it
  runs `ensure` before its internal plan), so an explicit flag is the
  only thing that makes `apply` work on a fresh namespace. See
  [Security model](security-model.md).

## Confirmation

When a plan contains **deletes** (pruned objects or replaced resources),
`apply` asks for confirmation first:

```
plan deletes 2 object(s); apply these changes? [y/N]
```

`--yes` skips the prompt (CI; `--auto-approve` is its hidden alias). A
plan with no deletes never prompts.

## Machine-readable plans

```bash
afon plan -f flow.yaml -o json
```

Emits structured entries (id, status, reason, diff summary) on stdout;
banners go to stderr so the JSON stays parseable.

Next: [Caching](caching.md).
