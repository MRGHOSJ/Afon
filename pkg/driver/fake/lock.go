package fake

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/MRGHOSJ/afon/pkg/driver"
	"github.com/gofrs/flock"
)

var _ driver.Locker = (*Driver)(nil)

// Lock implements driver.Locker: an exclusive flock on a "lock" file
// beside the state file (…/.afon/lock), so every process rooted at the
// same state dir serializes its applies (engine rule 6). The lock is
// per state dir, not per flow: flows sharing a driver share the lock.
// In-memory drivers (path == "") have no file to lock and return a
// no-op session — unit tests coordinate nothing.
//
// Unlike the Kubernetes lease, flock has no age: a live holder holds
// until Release and the kernel frees the lock when the holder's
// process dies, so a busy lock refuses immediately (*ErrLockHeld)
// instead of waiting for an expiry.
func (d *Driver) Lock(ctx context.Context, flow string) (driver.LockSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.path == "" {
		return noopSession{}, nil
	}
	lockPath := filepath.Join(filepath.Dir(d.path), "lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, fmt.Errorf("fake driver: creating lock dir: %w", err)
	}
	f := flock.New(lockPath)
	held, err := f.TryLock()
	if err != nil {
		return nil, fmt.Errorf("fake driver: locking %s: %w", lockPath, err)
	}
	if !held {
		return nil, &driver.ErrLockHeld{}
	}
	return &fileSession{f: f}, nil
}

// fileSession is a held flock. Unlock frees the kernel lock and closes
// the handle; Release runs it once (later calls repeat the first
// result), and even if Release never runs, process exit frees the
// lock — a stuck session can slow the next apply, never wedge it.
type fileSession struct {
	f    *flock.Flock
	once sync.Once
	err  error
}

func (s *fileSession) Release(context.Context) error {
	s.once.Do(func() { s.err = s.f.Unlock() })
	return s.err
}

// noopSession is Lock's result for in-memory drivers: nothing to
// release, every call succeeds.
type noopSession struct{}

func (noopSession) Release(context.Context) error { return nil }
