package kirocli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/cplieger/go/kirocli/internal/pathless"
)

// The session store's layout: <kiro home>/sessions/<bucket>/sess_<id>/session.json, and each bucket's
// workflows/<workflow id>/workflow-state.json.
const (
	// SessionsDirName is the session store's directory under the kiro home.
	SessionsDirName = "sessions"
	// CLIDirName is the directory in the store that holds per-session sidecar files; it is not a bucket.
	CLIDirName = "cli"
	// WorkflowsDirName is a bucket's directory of workflow run state, one directory per workflow id.
	WorkflowsDirName = "workflows"
	// SessionRecordName is a session directory's record file.
	SessionRecordName = "session.json"
	// RunStateName is a workflow run directory's state file.
	RunStateName = "workflow-state.json"
)

var (
	errZeroSessionID = errors.New("kirocli: zero session id")
	errLinkedBucket  = errors.New("kirocli: session bucket is a link")
	errLinkedSession = errors.New("kirocli: session entry is a link")
	errSessionNotDir = errors.New("kirocli: session entry is not a directory")
)

// SessionDir returns bucketDir/id, the session's directory in one bucket. It refuses the zero id.
func SessionDir(bucketDir string, id SessionID) (string, error) {
	if id == (SessionID{}) {
		return "", errZeroSessionID
	}
	return filepath.Join(bucketDir, id.s), nil
}

// SessionDirs returns sessionsDir/<bucket>/id for every bucket holding a directory named id, in bucket name order, as
// kiro-cli finds a session. A store entry that is neither a directory nor a link, [CLIDirName], and a bucket where
// Lstat finds nothing at id are skipped. Anything else returns an error and no list: a linked bucket, a link or another
// non-directory at id, or a failure to list the store or Lstat id. It refuses the zero id.
func SessionDirs(sessionsDir string, id SessionID) ([]string, error) {
	if id == (SessionID{}) {
		return nil, errZeroSessionID
	}
	buckets, err := os.ReadDir(sessionsDir)
	if err != nil {
		return nil, pathless.Error("session store unreadable", err)
	}
	var out []string
	for _, b := range buckets {
		if b.Name() == CLIDirName {
			continue
		}
		if b.Type()&fs.ModeSymlink != 0 {
			return nil, errLinkedBucket
		}
		if !b.IsDir() {
			continue
		}
		p := filepath.Join(sessionsDir, b.Name(), id.s)
		fi, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return nil, pathless.Error("session entry unreadable", err)
		case fi.Mode()&fs.ModeSymlink != 0:
			return nil, errLinkedSession
		case !fi.IsDir():
			return nil, errSessionNotDir
		default:
			out = append(out, p)
		}
	}
	return out, nil
}
