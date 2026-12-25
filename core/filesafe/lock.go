package filesafe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Lock is a lock that is held. The system releases it when the process ends,
// however it ends.
type Lock struct{ f *os.File }

// held keeps the locks nobody points to any more. Without it the garbage
// collector would close their files, and with that release them, in an app that
// takes a lock for its whole life and drops the value.
var held sync.Map

// lockEvery is how long Lock waits between two tries. A blocking flock could
// not be ended by a context.
const lockEvery = 50 * time.Millisecond

// Lock waits until it holds the lock on the file name, or until ctx ends; the
// error then wraps [ErrLocked] and that of ctx. The file is made when it is
// missing. Never remove it: two processes could then each hold a lock, one on
// the old file and one on the new. Lock a file of its own, such as
// "state.json.lock", since Write replaces the file it writes.
//
// One Lock at a time holds, also within one process. Over a network disk it
// may count for one machine only.
func (d *Dir) Lock(ctx context.Context, name string) (*Lock, error) {
	err := ctx.Err()
	for err == nil {
		var l *Lock
		l, err = d.TryLock(name)
		if !errors.Is(err, ErrLocked) {
			return l, err
		}
		select {
		case <-ctx.Done():
			err = fmt.Errorf("%w: %w", ErrLocked, ctx.Err())
		case <-time.After(lockEvery):
			err = nil
		}
	}
	return nil, pathError("lock", filepath.Join(d.path, name), err)
}

// TryLock is Lock without waiting: it answers ErrLocked at once.
func (d *Dir) TryLock(name string) (*Lock, error) {
	// Open for writing, which NFS and SMB ask for before they lock.
	f, err := d.open(name, os.O_RDWR|os.O_CREATE)
	if err != nil {
		return nil, pathError("lock", filepath.Join(d.path, name), err)
	}
	err = syscall.EINTR
	for err == syscall.EINTR {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		f.Close()
		if err == syscall.EWOULDBLOCK {
			err = ErrLocked
		}
		return nil, pathError("lock", filepath.Join(d.path, name), err)
	}
	l := &Lock{f: f}
	held.Store(l, nil)
	return l, nil
}

// Close releases the lock. The file stays.
func (l *Lock) Close() error {
	held.Delete(l)
	return l.f.Close()
}

// File is the locked file, to look at who owns it or to write a note into it.
func (l *Lock) File() *os.File { return l.f }
