package sealed

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// mkfifo makes a FIFO at path, at 0600.
func mkfifo(path string) error { return syscall.Mkfifo(path, 0o600) }

// tryLease takes the lock at path as lockFile does, without waiting.
func tryLease(path string) (*lease, error) {
	dir, err := filesafe.Open(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	lock, err := dir.TryLock(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	return &lease{lock: lock}, nil
}

// stagingFailed is a write that failed before its rename, renameFailed one
// whose rename reported an error and may have worked.
func stagingFailed(cause error) error { return &writeError{err: cause} }
func renameFailed(cause error) error  { return &writeError{err: cause, renamed: true} }

// tempName is a name a write gives its temporary file.
func tempName() string { return ".atomicfile-1.tmp" }

// fileIdentity tells one generation of a file from the next: a write gives it
// another inode or, in place, another time.
type fileIdentity struct {
	info    os.FileInfo
	changed time.Time
}

func identify(info fs.FileInfo) fileIdentity {
	return fileIdentity{info: info, changed: info.ModTime()}
}

func (id fileIdentity) Matches(info fs.FileInfo) bool {
	return id.info != nil && info != nil && id.changed.Equal(info.ModTime()) && os.SameFile(id.info, info)
}
