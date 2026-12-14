package kirocli

import (
	"errors"
	"os"
	"path/filepath"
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

var errZeroSessionID = errors.New("kirocli: zero session id")

// SessionDir returns bucketDir/id, the session's directory in one bucket. It refuses the zero id.
func SessionDir(bucketDir string, id SessionID) (string, error) {
	if id == (SessionID{}) {
		return "", errZeroSessionID
	}
	return filepath.Join(bucketDir, id.s), nil
}

// SessionDirs returns sessionsDir/<bucket>/id for every bucket holding a directory named id, in bucket name order, as
// kiro-cli finds a session. A bucket and a session directory are each a real directory, not a link, and [CLIDirName]
// is not a bucket; an entry Lstat cannot read is passed over. It refuses the zero id, and its only other error is the
// store's listing.
func SessionDirs(sessionsDir string, id SessionID) ([]string, error) {
	if id == (SessionID{}) {
		return nil, errZeroSessionID
	}
	buckets, err := os.ReadDir(sessionsDir)
	if err != nil {
		return nil, fail("session store unreadable", err)
	}
	var out []string
	for _, b := range buckets {
		if !b.IsDir() || b.Name() == CLIDirName {
			continue
		}
		p := filepath.Join(sessionsDir, b.Name(), id.s)
		if fi, err := os.Lstat(p); err == nil && fi.IsDir() {
			out = append(out, p)
		}
	}
	return out, nil
}
