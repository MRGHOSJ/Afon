# Release record schema

`afon.release/v1` — the wire format of Afon's release records. Each
record is stored as one Secret in the flow's **target namespace**:

```
name: afon.release.<flow-name>.v<sequence>
type: (opaque; Afon-managed)
```

A backend that cannot parse the `apiVersion` **refuses loudly** —
silently reading a future format is worse than failing.

## Record fields

| Field | Type | Required | Meaning |
|---|---|---|---|
| `apiVersion` | string | yes | Must be `afon.release/v1` |
| `flow` | string | yes | Flow name (`metadata.name`) |
| `sequence` | int ≥ 1 | yes | Release number (`v1`, `v2`, …), assigned by `Start` |
| `status` | enum | yes | `pending` \| `succeeded` \| `failed` \| `rolledback` (reserved — never written; rollback records are `succeeded`) |
| `trigger` | enum | yes | `manual` (explicit apply) \| `rollback` (explicit rollback) \| `auto` (automatic failure rollback) |
| `targets` | list of string | no | Deploy targets the release touched (the resolved kubeconfig context for k8s runs). Absent on records written before targets existed. |
| `previousSequence` | int | no | Sequence this record succeeded (set by the backend) |
| `rolledBackTo` | int | no | On rollback records: the sequence replayed (must be `1..sequence-1`) |
| `startedAt` | timestamp | yes | When the record was reserved (before any node runs) |
| `finishedAt` | timestamp | yes* | Required for every status **except** `pending` |
| `manifests` | list | no | `{node, yaml}` — each resource node's YAML stream **exactly as applied**. Rollback replays these instead of re-rendering. |
| `inventory` | list | no | Live objects claimed at record time (see below) |
| `error` | string | no | Failure reason (crash promotion: `interrupted: pending since … (run never finalized)`) |

\* Backends fill `finishedAt` at promote time.

### Inventory objects

| Field | Meaning |
|---|---|
| `group`, `version`, `kind`, `namespace`, `name` | Object identity |
| `node` | The resource node whose desired set included it (rollback re-applies under this owner) |
| `target` | The deploy target it was read from (like `targets` above; absent the same way) |
| `uid` | Live UID at record time |
| `hash` | Hex sha256 of the object's canonical live form (volatile keys stripped) — what `status` compares |

## Invariants (validated before every write)

- `apiVersion` matches, `flow` non-empty, `sequence ≥ 1`.
- `status` and `trigger` are known enum values.
- `startedAt` set; `finishedAt` set unless `status == pending`.
- `rolledBackTo`, when set, is a **past** sequence (`1..sequence-1`).
- A `pending` record has no `finishedAt` yet (it isn't final).

## Lifecycle and guards

```
Start() ──► pending ──► succeeded | failed
              ▲
              └── concurrency is the lock's job, not the record's
```

- **`Start` reserves the sequence and writes `pending` before any node
  runs.** The record refuses nothing — concurrent applies are
  serialized by the per-target **lock** (a Lease named `afon-lock` in
  the target namespace; the fake driver locks a file beside its
  state). A second apply while the lock is held is refused:
  ```
  another apply is in progress: target lock held by flow "hello"
  ```
- **Crash recovery:** a `pending` record with no live run is a crashed
  run. The holder's lease expires on its own (30s duration, renewed
  every 10s), so the next apply just takes the lock; its `Start` then
  promotes the leftover record to `failed` with
  `error: interrupted: pending since … (run never finalized)` before
  reserving its own sequence. No flag, no staleness window.
- **Retention:** the newest **10** records per flow are kept; older ones
  are pruned after each promote.
- **Append-only:** nothing is ever edited in place — rollback writes a
  new record. The one exception is the crash promotion above, which
  finalizes a `pending` record that will never finish.

## Status semantics

| Status | Restorable as rollback target? | Inventory |
|---|---|---|
| `succeeded` | yes | full |
| `rolledback` | reserved — never written (rollback records are `succeeded`) | — |
| `failed` | **no** — partial state, manifests success-only | claims live objects it touched (so later prunes can clean up) |
| `pending` | no (not final) | — |

## Who reads/writes records

| Command | Access |
|---|---|
| `apply` | `Start` → (nodes) → promote to terminal |
| `history` | list, newest first (keeps 10) |
| `status` | last successful record vs live inventory hashes (newer attempt reported alongside) |
| `rollback` | read target record's manifests/inventory; write new record |
| `plan` | may prune inventory through the backend (owner-scoped) |

Fake driver: no records at all (`rollback` refuses without
`--driver k8s`).

## Related

- [Releases and rollback](../concepts/releases-and-rollback.md) — the
  behavior this schema implements
- [CLI: history/status/rollback](cli.md)
