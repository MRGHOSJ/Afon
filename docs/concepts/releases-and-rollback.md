# Releases and rollback

Every successful-or-not `apply` with the k8s driver writes a **release
record**: a numbered, append-only account of what went out. Records live
in the cluster as Secrets in the target namespace:

```
afon.release.<flow-name>.v<sequence>
```

## Record lifecycle

```
                ┌──────────────┐
   Start() ───► │   pending    │  written BEFORE any node runs
                └──────┬───────┘         (the crash marker)
                       │
        ┌──────────────┴──────────────┐
        ▼                             ▼
  ┌───────────┐                ┌──────────┐
  │ succeeded │                │  failed  │
  └───────────┘                └──────────┘
```

| Status | Meaning |
|---|---|
| `pending` | The apply is (or was) in flight. A leftover `pending` record with no live run is a **crash marker** — the next run promotes it to `failed` before starting. |
| `succeeded` | Every node finished; the record holds the applied manifests + inventory. Rollback replays also end here, distinguished by `trigger`. |
| `failed` | The run failed or was cancelled (Ctrl-C), or was promoted from `pending` after a crash. Partial state is *inventoried* (live objects it touched are claimed so a later rollback can prune them); manifests stay success-only. |
| `rolledback` | **Reserved** — in the enum but never written: rollback records are `succeeded` with `trigger: rollback` / `auto` and a `rolledBackTo` naming the sequence they replayed. |

Triggers: `manual` (explicit apply), `rollback` (explicit rollback),
`auto` (automatic failure rollback after a failed node).

**Append-only:** a rollback never edits history — it writes a *new*
record naming what it replayed. The newest 10 records per flow are kept.

## Concurrency and crash detection

Applies to the same target are serialized by a **lock**, not by the
records. The lock is a Lease named `afon-lock` in the target namespace
(the fake driver locks a file beside its state):

- A second `apply` while the lock is held is **refused**:
  ```
  another apply is in progress: target lock held by flow "hello"
  ```
- The holder renews every 10s for a 30s duration. A holder that
  **crashed** (killed process, slept laptop) stops renewing; after the
  remaining duration the next apply simply takes the lock over — no
  flag, just re-run.
- That next run then finds the crashed run's leftover `pending` record
  and promotes it to `failed` before reserving its own sequence:
  ```
  error: interrupted: pending since 2026-11-16 09:00:00 (run never finalized)
  ```
  Records guard nothing on their own — `pending` is purely the crash
  marker.

## `history`

```bash
afon history -f flow.yaml --driver k8s --context <ctx>
```

```
SEQ  STATUS     TRIGGER  AGE  OBJECTS
7    succeeded  manual   23h  2
6    failed     manual   23h  0
5    succeeded  rollback 2d   1
```

Newest first. `OBJECTS` is the inventory size. `-o json` for scripting.

## `status`

```bash
afon status -f flow.yaml --driver k8s --context <ctx>
```

Compares **live cluster state** against the last successful release's
inventory (content hashes of canonical live objects). Output is
deliberately terse:

```
release v7: succeeded (manual, started 23h ago)
  ok 2
```

**Always exits 0** once the comparison runs — divergence appears in the
output, not the exit code (use `-o json` to gate in CI). Note: the
comparison anchors on the **last successful** release, so a newer
`failed` or `pending` attempt never hides the state you actually have —
it appears as one extra line
(`newest attempt v8: failed (see "afon history")`). Pass `--latest`
to anchor on the newest record instead.

> Record commands (`history` / `status` / `rollback`) need
> `--driver k8s --context <ctx>` — the default `fake` driver has no
> release records and refuses with
> `release records require the k8s driver`.

## `rollback`

```bash
afon rollback -f flow.yaml --driver k8s --context <ctx>          # replay v(n-1)
afon rollback -f flow.yaml --driver k8s --context <ctx> --to 5   # replay v5
```

- Replays the **recorded manifests exactly as they were applied** — it
  does not re-render the flow (the flow may have changed; the record is
  ground truth).
- Prunes objects the target release does not own (owner labels).
- Writes a **new** record (`trigger: rollback`, `rolledBackTo: N`).
- Requires `--driver k8s` (fake driver has no records).
- Same wait/confirm flags as `apply`.
- **Limits:** rollback cannot undo database migrations, volume contents,
  CRD schema changes, or anything outside the cluster.

## Automatic rollback: `onFailure: rollback`

```yaml
- id: deploy
  type: k8s-apply
  config:
    manifests: ${web.rendered}
  onFailure: rollback
```

When this node fails (including a failed readiness wait), the engine
automatically rolls back to the previous release and records it with
`trigger: auto` — the run prints `rolling back to release N`. The
default behavior without the field is `halt`: stop scheduling, record
`failed`, leave state as-is for you to inspect.

## What failed records are for

A `failed` record inventories the live objects that run touched. That
inventory lets a later `rollback` (or a later apply's prune) clean up
partial state — nothing is orphaned just because the run died halfway.

Next: [Cluster profile](cluster-profile.md).
