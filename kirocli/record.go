package kirocli

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// MaxSessionRecordBytes bounds a session.json read. A real one is a few KiB to tens of KiB, most of it steering
// kiro-cli copies in, so the bound leaves it room to grow; a larger file is corrupt or hostile.
const MaxSessionRecordBytes = 1 << 20

var (
	errRecordNotObject  = errors.New("kirocli: session record is not a JSON object")
	errRecordID         = errors.New("kirocli: session record names no session id")
	errRecordMember     = errors.New("kirocli: session record member has the wrong type")
	errRecordDangling   = errors.New("kirocli: session record is a link to nothing")
	errRecordNotRegular = errors.New("kirocli: session record is not a regular file")
	errRecordTooLarge   = errors.New("kirocli: session record is too large")
)

// SessionRecord is what a reader of the session store takes from a session.json.
type SessionRecord struct {
	ID             SessionID // "id"
	Title          string    // "title"
	WorkflowID     string    // "_meta.kiro.workflow.workflowId", set on a workflow step's session
	WorkspacePaths []string  // "workspacePaths": the session's working directory, then its added directories
}

// DecodeSessionRecord decodes a session.json the way kiro-cli reads it: exact member names with no case folding, and
// the last of duplicate members wins. "id" must pass [ParseSessionID]. Any other member may be absent or null, and a
// present member of the wrong type is an error.
func DecodeSessionRecord(data []byte) (SessionRecord, error) {
	var top map[string]json.RawMessage
	if json.Unmarshal(data, &top) != nil {
		return SessionRecord{}, errRecordNotObject
	}
	var raw string
	if member(top, "id", &raw) != nil {
		return SessionRecord{}, errRecordID
	}
	id, err := ParseSessionID(raw)
	if err != nil {
		return SessionRecord{}, errRecordID
	}
	rec := SessionRecord{ID: id}
	workflow, err := object(top, "_meta", "kiro", "workflow")
	if err != nil {
		return SessionRecord{}, err
	}
	for _, err := range []error{
		member(top, "title", &rec.Title),
		member(top, "workspacePaths", &rec.WorkspacePaths),
		member(workflow, "workflowId", &rec.WorkflowID),
	} {
		if err != nil {
			return SessionRecord{}, err
		}
	}
	return rec, nil
}

// object follows path through nested objects; nil when a member on it is absent or null.
func object(obj map[string]json.RawMessage, path ...string) (map[string]json.RawMessage, error) {
	for _, key := range path {
		var next map[string]json.RawMessage
		if err := member(obj, key, &next); err != nil || next == nil {
			return nil, err
		}
		obj = next
	}
	return obj, nil
}

// member decodes obj[key] into dst, leaving dst alone when the member is absent or null.
func member(obj map[string]json.RawMessage, key string, dst any) error {
	raw, ok := obj[key]
	if !ok {
		return nil
	}
	if json.Unmarshal(raw, dst) != nil {
		return errRecordMember
	}
	return nil
}

// ReadSessionRecord reads sessionDir's session.json the way kiro-cli loads it: links followed, a regular file only,
// at most [MaxSessionRecordBytes], then [DecodeSessionRecord]. A missing record matches fs.ErrNotExist and a link to
// nothing does not. Errors carry a fixed reason and at most an errno, never the path.
func ReadSessionRecord(sessionDir string) (SessionRecord, error) {
	data, err := readRecord(filepath.Join(sessionDir, SessionRecordName))
	if err != nil {
		return SessionRecord{}, err
	}
	return DecodeSessionRecord(data)
}

func readRecord(path string) ([]byte, error) {
	f, err := openRecord(path)
	if err != nil {
		if _, lerr := os.Lstat(path); errors.Is(err, fs.ErrNotExist) && lerr == nil {
			return nil, errRecordDangling
		}
		return nil, fail("session record unopenable", err)
	}
	defer func() { _ = f.Close() }() // read-only
	fi, err := f.Stat()
	if err != nil {
		return nil, fail("session record unreadable", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, errRecordNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxSessionRecordBytes+1))
	if err != nil {
		return nil, fail("session record unreadable", err)
	}
	if len(data) > MaxSessionRecordBytes {
		return nil, errRecordTooLarge
	}
	return data, nil
}
