package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"time"
)

// leasePollInterval bounds how late a waiting AcquireLease sees a released
// lease.
const leasePollInterval = 50 * time.Millisecond

// errLeaseBusy is one attempt's answer while another holder has the lease.
var errLeaseBusy = errors.New("filesafe: lease busy")

// leaseLockedHook, when set by a test, runs after a lease's flock succeeds
// and before the check that the locked file is still the one at its path.
var leaseLockedHook func(path string)

// leaseTarget is the lock file one attempt works on: the cleaned absolute
// path when root is nil, else the cleaned name inside root.
type leaseTarget struct {
	root *os.Root
	name string
}

// lstat reads what is at the target now, through root when there is one, so
// Covers judges the name inside the same tree the lease was taken in.
func (t leaseTarget) lstat() (os.FileInfo, error) {
	if t.root != nil {
		return t.root.Lstat(t.name)
	}
	return os.Lstat(t.name)
}

// pathLeaseTarget validates the absolute-path forms' argument.
func pathLeaseTarget(path string) (leaseTarget, error) {
	clean, err := validateAbsClean(path)
	if err != nil {
		return leaseTarget{}, err
	}
	return leaseTarget{name: clean}, nil
}

// rootLeaseTarget validates the InRoot forms' arguments.
func rootLeaseTarget(root *os.Root, name string) (leaseTarget, error) {
	if root == nil {
		return leaseTarget{}, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootEntry(name)
	if err != nil {
		return leaseTarget{}, err
	}
	return leaseTarget{root: root, name: clean}, nil
}

// Lease is a flock(2) on a lock file, held until Close, or until the *Lease is
// reclaimed, which closes its descriptor: exclusive from AcquireLease and
// TryLease, shared from AcquireSharedLease and TrySharedLease, and from each
// form's *InRoot sibling. flock belongs to the open file, so a second lease on
// one lock file in one process waits as another process's would. A lease holds
// no data: keep yours beside it, written with WriteFile under the lease. Every
// form fails with ErrModeUnsupported and errors.ErrUnsupported on Windows, and
// every *InRoot form on macOS and the BSDs (docs/leases.md).
type Lease struct {
	f      *os.File
	target leaseTarget
	// mu holds Reach's whole sample against Close.
	mu sync.Mutex
}

// AcquireLease takes an exclusive lease on the lock file at the absolute
// path, creating it at 0600 when absent (never a directory, never removed),
// retrying every 50 ms until it is free or ctx is done. No attempt starts
// once ctx is done; one done at the call returns ctx.Err(), and one that ends
// the wait wraps it in ErrLeaseHeld, or in ErrRaced when the lock file was
// last found replaced. The lock file is data: only a bad path, a symlink
// (ErrSymlinkTarget), ErrNotRegular and ErrNotOwned refuse, as for
// CheckDataFile, never its mode or reach (docs/leases.md).
func AcquireLease(ctx context.Context, path string) (*Lease, error) {
	t, err := pathLeaseTarget(path)
	if err != nil {
		return nil, err
	}
	return acquireLease(ctx, t, false)
}

// TryLease is AcquireLease's single attempt: ErrLeaseHeld at once while
// another holder has the lease, and ErrRaced when the lock file was replaced
// between its open and its lock, or when the name no longer reaches the file
// it locked, which a retry resolves. Contention is reported about the name
// only while the locked file is still the one at it.
func TryLease(path string) (*Lease, error) {
	t, err := pathLeaseTarget(path)
	if err != nil {
		return nil, err
	}
	return tryLease(t, false)
}

// AcquireSharedLease takes a shared lease on the existing lock file at the
// absolute path, held by any number of shared holders together while no
// exclusive holder has it. It never creates the file: a missing one is an
// error matching fs.ErrNotExist. Otherwise it waits, refuses and fails as
// AcquireLease does.
func AcquireSharedLease(ctx context.Context, path string) (*Lease, error) {
	t, err := pathLeaseTarget(path)
	if err != nil {
		return nil, err
	}
	return acquireLease(ctx, t, true)
}

// TrySharedLease is AcquireSharedLease's single attempt, answering as
// TryLease does.
func TrySharedLease(path string) (*Lease, error) {
	t, err := pathLeaseTarget(path)
	if err != nil {
		return nil, err
	}
	return tryLease(t, true)
}

// AcquireLeaseInRoot is AcquireLease on name inside root. One attempt resolves
// the lock file's parent once, works through it, and opens the lock file's own
// name with a no-follow openat(2), so neither a swapped ancestor nor a symlink
// at name redirects the lock. It then confirms the locked file is the one name
// reaches, or returns ErrRaced; that confirmation is an identity match on one
// completed lookup, as Covers explains. name must be relative, NUL-free and
// name an entry (ErrEmptyPath, ErrUnsafePath); a nil root is ErrUnsafePath.
// Covers reads through root, so keep it open; Close never closes it.
func AcquireLeaseInRoot(ctx context.Context, root *os.Root, name string) (*Lease, error) {
	t, err := rootLeaseTarget(root, name)
	if err != nil {
		return nil, err
	}
	return acquireLease(ctx, t, false)
}

// TryLeaseInRoot is AcquireLeaseInRoot's single attempt, answering as
// TryLease does. The caller owns root and keeps it open while it holds the
// lease.
func TryLeaseInRoot(root *os.Root, name string) (*Lease, error) {
	t, err := rootLeaseTarget(root, name)
	if err != nil {
		return nil, err
	}
	return tryLease(t, false)
}

// AcquireSharedLeaseInRoot is AcquireSharedLease on name inside root, taken
// and re-checked through root as AcquireLeaseInRoot does. It never creates
// the lock file: a missing one is an error matching fs.ErrNotExist, and it
// opens nothing in that case, so a symlink appearing at the name cannot be
// locked in the lock file's place. The caller owns root and keeps it open
// while it holds the lease.
func AcquireSharedLeaseInRoot(ctx context.Context, root *os.Root, name string) (*Lease, error) {
	t, err := rootLeaseTarget(root, name)
	if err != nil {
		return nil, err
	}
	return acquireLease(ctx, t, true)
}

// TrySharedLeaseInRoot is AcquireSharedLeaseInRoot's single attempt,
// answering as TryLease does. The caller owns root and keeps it open while
// it holds the lease.
func TrySharedLeaseInRoot(root *os.Root, name string) (*Lease, error) {
	t, err := rootLeaseTarget(root, name)
	if err != nil {
		return nil, err
	}
	return tryLease(t, true)
}

// acquireLease reopens the target on every poll, so a lock file replaced
// while it waits is the one it locks.
func acquireLease(ctx context.Context, t leaseTarget, shared bool) (*Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ticker := time.NewTicker(leasePollInterval)
	defer ticker.Stop()
	for {
		l, err := takeLease(t, shared)
		if !errors.Is(err, errLeaseBusy) && !errors.Is(err, ErrRaced) {
			return l, err
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
		if ctx.Err() != nil {
			return nil, waitEnded(ctx, t.name, err)
		}
	}
}

// waitEnded is the answer when ctx ends a wait whose last attempt failed
// with last: ErrRaced when the lock file was replaced, else ErrLeaseHeld.
func waitEnded(ctx context.Context, name string, last error) error {
	if errors.Is(last, ErrRaced) {
		return fmt.Errorf("%w: %w", last, ctx.Err())
	}
	return &NameError{name: new(name), Class: ErrLeaseHeld, Detail: "the wait ended", cause: holdCause(ctx.Err())}
}

func tryLease(t leaseTarget, shared bool) (*Lease, error) {
	l, err := takeLease(t, shared)
	if errors.Is(err, errLeaseBusy) {
		return nil, &NameError{name: new(t.name), Class: ErrLeaseHeld}
	}
	return l, err
}

// Close releases the lease by closing its descriptor; the lock file stays,
// and so does the *os.Root an InRoot form took it through. A second Close
// returns an error matching fs.ErrClosed. Its cause holds no path, as
// Reach's does.
func (l *Lease) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return derivedErr(l.target.name, "close the lease", l.f.Close())
}

// Reach reports who besides the owner can reach the locked file now, judged
// at each call on the lease's descriptor as CheckDataFile judges a file, so a
// change since the take shows and another owner is ErrNotOwned. It answers for
// the locked file, not its name (Covers). A Close waits for a Reach in
// progress; after Close it returns an error matching fs.ErrClosed. Its cause
// holds no path, since the descriptor's name can be a temp the lease staged.
func (l *Lease) Reach() (*Reach, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	reach, err := checkDataFile(l.f, l.target.name)
	return reach, derivedErr(l.target.name, "check the locked file", err)
}

// Covers reports whether the lock file this lease locked is still the one at
// its name, read through the *os.Root it was taken through when it has one,
// so a closed root is an error rather than a verdict. It is false when
// nothing is there or another file is (the file was removed, and perhaps made
// again); any other stat failure is the error, which is evidence of neither:
// the descriptor's, whose cause holds no path, as Reach's does, or the name's.
// True means the stat on the lookup it completed matched, not that the name
// denoted the locked file throughout the call, so a stronger inference needs
// stable ancestors or a pinned immediate parent (docs/leases.md).
func (l *Lease) Covers() (bool, error) {
	held, err := l.f.Stat()
	if err != nil {
		return false, derivedErr(l.target.name, "stat the locked file", err)
	}
	at, err := l.target.lstat()
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, nameOSErr(l.target.name, "stat the lock file's name", err)
	}
	return os.SameFile(held, at), nil
}
