package kirocli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/kirocli/internal/pathless"
)

// MaxSessionRecordBytes bounds a session.json read. A real one is a few KiB to tens of KiB, most of it steering
// kiro-cli copies in, so the bound leaves it room to grow; a larger file is corrupt or hostile.
const MaxSessionRecordBytes = 1 << 20

var (
	errRecordNotObject   = errors.New("kirocli: session record is not a JSON object")
	errRecordID          = errors.New("kirocli: session record names no session id")
	errRecordLink        = errors.New("kirocli: session record is a link")
	errRecordNotRegular  = errors.New("kirocli: session record is not a regular file")
	errRecordTooLarge    = errors.New("kirocli: session record is too large")
	errSessionDirNotAbs  = errors.New("kirocli: session directory is not an absolute path")
	errSessionDirNotReal = errors.New("kirocli: session directory is a link or not a directory")
)

// SessionRecord is what a reader of the session store takes from a session.json.
type SessionRecord struct {
	ID             SessionID // "id"
	Title          string    // "title"
	WorkflowID     string    // "_meta.kiro.workflow.workflowId", set on a workflow step's session
	WorkspacePaths []string  // "workspacePaths": the session's working directory, then its added directories
}

// DecodeSessionRecord decodes a session.json the way kiro-cli reads it: exact member names with no case folding, and
// the last of duplicate members wins. "id" must be a string that passes [ParseSessionID]. Every other field is left
// zero when its member is absent, null or of another type, so a change to one member costs a reader only that field.
func DecodeSessionRecord(data []byte) (SessionRecord, error) {
	var top map[string]json.RawMessage
	if json.Unmarshal(data, &top) != nil || top == nil {
		return SessionRecord{}, errRecordNotObject
	}
	id, err := ParseSessionID(value[string](top, "id"))
	if err != nil {
		return SessionRecord{}, errRecordID
	}
	workflow := top
	for _, key := range []string{"_meta", "kiro", "workflow"} {
		workflow = value[map[string]json.RawMessage](workflow, key)
	}
	return SessionRecord{
		ID:             id,
		Title:          value[string](top, "title"),
		WorkflowID:     value[string](workflow, "workflowId"),
		WorkspacePaths: value[[]string](top, "workspacePaths"),
	}, nil
}

// value decodes obj[key] as a T, or returns T's zero value when the member is absent, null or of another type.
func value[T any](obj map[string]json.RawMessage, key string) T {
	var v T
	if raw, ok := obj[key]; ok && json.Unmarshal(raw, &v) != nil {
		var zero T
		return zero
	}
	return v
}

// ReadSessionRecord reads sessionDir's session.json, then [DecodeSessionRecord]. sessionDir must be an absolute path
// to a real directory, not a link; session.json must be a regular file, not a link, of at most
// [MaxSessionRecordBytes]. A FIFO in its place does not block the read. The directories above sessionDir are not
// checked: [SessionDirs] reports a linked bucket, and kiro-cli refuses one. A missing directory or record matches
// fs.ErrNotExist, and a link to nothing does not. Errors carry a fixed reason and at most an errno, never the path.
func ReadSessionRecord(ctx context.Context, sessionDir string) (SessionRecord, error) {
	if !filepath.IsAbs(sessionDir) {
		return SessionRecord{}, errSessionDirNotAbs
	}
	// Lstat follows a link before a trailing "/" or "/.", so the path is cleaned first.
	sessionDir = filepath.Clean(sessionDir)
	fi, err := os.Lstat(sessionDir)
	if err != nil {
		return SessionRecord{}, pathless.Error("session directory unreadable", err)
	}
	if !fi.IsDir() {
		return SessionRecord{}, errSessionDirNotReal
	}
	data, err := readRecord(ctx, filepath.Join(sessionDir, SessionRecordName))
	if err != nil {
		return SessionRecord{}, err
	}
	return DecodeSessionRecord(data)
}

func readRecord(ctx context.Context, path string) ([]byte, error) {
	f, _, err := filesafe.OpenRegularNoFollow(path)
	if err != nil {
		return nil, recordError(ctx, "session record unopenable", err)
	}
	defer func() { _ = f.Close() }() // read-only
	data, err := filesafe.ReadBoundedFile(ctx, f, MaxSessionRecordBytes)
	if err != nil {
		return nil, recordError(ctx, "session record unreadable", err)
	}
	return data, nil
}

// recordError maps a filesafe refusal to a fixed reason, since filesafe's errors render the path.
func recordError(ctx context.Context, reason string, err error) error {
	switch {
	case errors.Is(err, filesafe.ErrSymlinkTarget):
		return errRecordLink
	case errors.Is(err, filesafe.ErrNotRegular):
		return errRecordNotRegular
	case errors.Is(err, filesafe.ErrFileTooLarge):
		return errRecordTooLarge
	case ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return ctx.Err()
	}
	return pathless.Error(reason, err)
}
