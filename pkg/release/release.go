// Package release records one release per apply: the record model and
// the Backend interface the engine writes through. It is stdlib-only —
// the Kubernetes implementation lives in pkg/driver/k8s, test doubles
// live with their tests. Concurrent applies are refused by the
// target's exclusive lock (driver.Locker), not by records: a pending
// record only marks a run in flight for status, never guards entry.
package release

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// APIVersion identifies the record wire format. A record whose
// apiVersion differs is rejected by every backend: silently reading a
// future format is worse than failing loudly.
const APIVersion = "afon.release/v1"

// KeepCount is how many records the backend keeps per flow. The newest
// KeepCount are retained; older ones are pruned after each Promote.
const KeepCount = 10

// Status is a record's lifecycle state.
type Status string

const (
	// StatusPending is written before scheduling: the apply is (or was)
	// in flight. The target lock keeps at most one per flow; status
	// shows a pending record as an attempt that never finalized.
	StatusPending Status = "pending"
	// StatusSucceeded means every node finished without failure.
	StatusSucceeded Status = "succeeded"
	// StatusFailed means the run failed or was cancelled; partial state
	// may exist and is inventoried (inventory claims live objects so a
	// later rollback can prune them; manifests stay success-only).
	StatusFailed Status = "failed"
	// StatusRolledBack marks a rollback record whose apply completed.
	StatusRolledBack Status = "rolledback"
)

// Valid reports whether s is a known status.
func (s Status) Valid() bool {
	switch s {
	case StatusPending, StatusSucceeded, StatusFailed, StatusRolledBack:
		return true
	}
	return false
}

// Trigger says who initiated the recorded operation.
type Trigger string

const (
	// TriggerManual is an explicit afon apply.
	TriggerManual Trigger = "manual"
	// TriggerAuto marks automatic failure rollbacks — the onFailure:
	// rollback path — so the audit trail distinguishes them from an
	// operator-run rollback.
	TriggerAuto Trigger = "auto"
	// TriggerRollback marks records written by a manual rollback the
	// operator asked for (afon rollback).
	TriggerRollback Trigger = "rollback"
)

// Valid reports whether t is a known trigger.
func (t Trigger) Valid() bool {
	switch t {
	case TriggerManual, TriggerAuto, TriggerRollback:
		return true
	}
	return false
}

// InventoryObject is one live object in a record's inventory: identity
// (group/version/kind/namespace/name), the node that owns it (rollback
// re-applies each object under its recorded owner), and the UID + content
// hash captured at record time for status comparison.
type InventoryObject struct {
	Group     string `json:"group,omitempty"`
	Version   string `json:"version"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	// Node is the resource node whose desired set included this object.
	Node string `json:"node"`
	// Target names the deploy target this object was read from — the
	// resolved kubeconfig context for k8s runs. Absent like
	// Record.Targets (records written before targets existed).
	Target string `json:"target,omitempty"`
	UID    string `json:"uid"`
	// Hash is the hex sha256 of the object's canonical live form
	// (volatile keys stripped) as of record time.
	Hash string `json:"hash"`
}

// ManifestStream is one resource node's YAML stream exactly as it was
// applied. Rollback parses these instead of re-rendering the flow: the
// recorded manifests are the ground truth of what went out.
type ManifestStream struct {
	Node string `json:"node"`
	YAML string `json:"yaml"`
}

// Record is one release: a single apply (or rollback) of one flow,
// from reserved sequence to terminal state.
type Record struct {
	APIVersion string  `json:"apiVersion"`
	Flow       string  `json:"flow"`
	Sequence   int     `json:"sequence"`
	Status     Status  `json:"status"`
	Trigger    Trigger `json:"trigger"`
	// Targets names the deploy targets this release touched — the
	// resolved kubeconfig context for k8s runs. Absent on records
	// written before targets existed and on unnamed internal runs.
	Targets          []string `json:"targets,omitempty"`
	PreviousSequence int      `json:"previousSequence,omitempty"`
	// RolledBackTo is the release sequence a rollback restored from,
	// set only on rollback records (design §3: a rollback writes a new
	// revision naming what it replayed — append-only).
	RolledBackTo int               `json:"rolledBackTo,omitempty"`
	StartedAt    time.Time         `json:"startedAt"`
	FinishedAt   time.Time         `json:"finishedAt"`
	Manifests    []ManifestStream  `json:"manifests,omitempty"`
	Inventory    []InventoryObject `json:"inventory,omitempty"`
	Error        string            `json:"error,omitempty"`
}

// Validate checks the invariants every backend enforces before a
// write. A pending record has no FinishedAt yet; every other status
// must have one (the backend fills it at Promote).
func (r Record) Validate() error {
	switch {
	case r.APIVersion != APIVersion:
		return fmt.Errorf("release record: apiVersion %q not supported (want %q)", r.APIVersion, APIVersion)
	case r.Flow == "":
		return fmt.Errorf("release record: flow is required")
	case r.Sequence < 1:
		return fmt.Errorf("release record: sequence must be >= 1, got %d", r.Sequence)
	case !r.Status.Valid():
		return fmt.Errorf("release record: unknown status %q", r.Status)
	case !r.Trigger.Valid():
		return fmt.Errorf("release record: unknown trigger %q", r.Trigger)
	case r.StartedAt.IsZero():
		return fmt.Errorf("release record: startedAt is required")
	case r.Status != StatusPending && r.FinishedAt.IsZero():
		return fmt.Errorf("release record: finishedAt is required for status %q", r.Status)
	case r.RolledBackTo != 0 && (r.RolledBackTo < 1 || r.RolledBackTo >= r.Sequence):
		return fmt.Errorf("release record: rolledBackTo must be a past sequence (1..%d), got %d",
			r.Sequence-1, r.RolledBackTo)
	}
	return nil
}

// Restorable reports whether this record's content represents a
// successfully applied state a rollback can target. Failed records are
// partial and never restorable; pending records are not final.
func (r Record) Restorable() bool {
	return r.Status == StatusSucceeded || r.Status == StatusRolledBack
}

// Backend persists release records for one flow. Every call takes a
// context; implementations must be safe for concurrent use.
type Backend interface {
	// Start reserves the next sequence and writes the pending record
	// before the apply schedules any node. A pending record found
	// first is promoted to failed: applies hold the target's
	// exclusive lock (driver.Locker), so a pending record can only
	// outlive a crashed run, never a live writer. The returned record
	// carries the assigned Sequence, PreviousSequence, and StartedAt
	// with Status still pending.
	Start(ctx context.Context, rec Record) (Record, error)
	// Promote finalizes a record Start returned: status, finishedAt
	// (filled when zero), manifests, inventory, and error. It also
	// prunes records beyond KeepCount. The record is durably written
	// even when pruning then fails.
	Promote(ctx context.Context, rec Record) error
	// Latest returns the highest-sequence record, or ok=false when the
	// flow has none.
	Latest(ctx context.Context) (Record, bool, error)
	// List returns every record for the flow, newest first.
	List(ctx context.Context) ([]Record, error)
	// Get returns one record by sequence, or ok=false when absent.
	Get(ctx context.Context, seq int) (Record, bool, error)
}

// Encode serializes a record in the canonical wire form backends
// store. Deterministic for a given record: JSON object keys are
// sorted, so tests can compare bytes.
func Encode(rec Record) ([]byte, error) {
	b, err := json.Marshal(rec)
	if err != nil {
		return nil, fmt.Errorf("encoding release v%d: %w", rec.Sequence, err)
	}
	return b, nil
}

// Decode parses a stored record and checks its wire format.
func Decode(data []byte) (Record, error) {
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, fmt.Errorf("decoding release record: %w", err)
	}
	if rec.APIVersion != APIVersion {
		return rec, fmt.Errorf("release record: apiVersion %q not supported (want %q)", rec.APIVersion, APIVersion)
	}
	return rec, nil
}
