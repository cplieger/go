package kirocli_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/kirocli"
)

func TestDecodeSessionRecord(t *testing.T) {
	t.Run("reads every member", func(t *testing.T) {
		rec, err := kirocli.DecodeSessionRecord([]byte(`{"id":"` + liveID + `","title":"Fix the build",` +
			`"workspacePaths":["/work/app","/work/lib"],"_meta":{"kiro":{"workflow":{"workflowId":"wf_1"}}},"extra":1}`))
		if err != nil {
			t.Fatal(err)
		}
		if rec.ID.String() != liveID {
			t.Errorf("ID = %q, want %q", rec.ID, liveID)
		}
		if rec.Title != "Fix the build" {
			t.Errorf("Title = %q", rec.Title)
		}
		if rec.WorkflowID != "wf_1" {
			t.Errorf("WorkflowID = %q", rec.WorkflowID)
		}
		if !slices.Equal(rec.WorkspacePaths, []string{"/work/app", "/work/lib"}) {
			t.Errorf("WorkspacePaths = %q", rec.WorkspacePaths)
		}
	})
	t.Run("an id alone is a record", func(t *testing.T) {
		rec, err := kirocli.DecodeSessionRecord([]byte(`{"id":"sess_abc","title":null,"_meta":{"kiro":null}}`))
		if err != nil || rec.ID.String() != "sess_abc" || rec.Title != "" || rec.WorkflowID != "" || rec.WorkspacePaths != nil {
			t.Errorf("DecodeSessionRecord = %+v, %v; want only the id", rec, err)
		}
	})
	t.Run("the last duplicate member wins", func(t *testing.T) {
		rec, err := kirocli.DecodeSessionRecord([]byte(`{"id":"sess_first","id":"sess_last"}`))
		if err != nil || rec.ID.String() != "sess_last" {
			t.Errorf("DecodeSessionRecord = %q, %v; want sess_last", rec.ID, err)
		}
	})
	refuse := map[string]string{
		"not json":             `{`,
		"an array":             `["sess_abc"]`,
		"null":                 `null`,
		"no id":                `{"title":"t"}`,
		"id in another case":   `{"ID":"sess_abc"}`,
		"id not a string":      `{"id":7}`,
		"id outside the gate":  `{"id":"sess_../escape"}`,
		"title not a string":   `{"id":"sess_abc","title":1}`,
		"paths not a list":     `{"id":"sess_abc","workspacePaths":"/work"}`,
		"meta not an object":   `{"id":"sess_abc","_meta":[]}`,
		"workflow id a number": `{"id":"sess_abc","_meta":{"kiro":{"workflow":{"workflowId":3}}}}`,
	}
	for name, data := range refuse {
		t.Run("refuses "+name, func(t *testing.T) {
			rec, err := kirocli.DecodeSessionRecord([]byte(data))
			if err == nil {
				t.Fatalf("DecodeSessionRecord(%s) = %+v, want an error", data, rec)
			}
			if strings.Contains(err.Error(), "escape") {
				t.Errorf("error %q holds record text", err)
			}
		})
	}
}

func writeRecord(t *testing.T, dir, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, kirocli.SessionRecordName), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadSessionRecord(t *testing.T) {
	t.Run("reads the record", func(t *testing.T) {
		dir := t.TempDir()
		writeRecord(t, dir, `{"id":"`+liveID+`"}`)
		rec, err := kirocli.ReadSessionRecord(dir)
		if err != nil || rec.ID.String() != liveID {
			t.Errorf("ReadSessionRecord = %q, %v; want %q", rec.ID, err, liveID)
		}
	})
	t.Run("reads a record of exactly the bound", func(t *testing.T) {
		dir := t.TempDir()
		head := `{"id":"sess_abc"}`
		writeRecord(t, dir, head+strings.Repeat(" ", kirocli.MaxSessionRecordBytes-len(head)))
		if _, err := kirocli.ReadSessionRecord(dir); err != nil {
			t.Errorf("ReadSessionRecord(at the bound) = %v, want nil", err)
		}
	})
	t.Run("refuses a record over the bound", func(t *testing.T) {
		dir := t.TempDir()
		head := `{"id":"sess_abc"}`
		writeRecord(t, dir, head+strings.Repeat(" ", kirocli.MaxSessionRecordBytes-len(head)+1))
		if _, err := kirocli.ReadSessionRecord(dir); err == nil {
			t.Error("ReadSessionRecord(over the bound) = nil, want an error")
		}
	})
	t.Run("a missing record matches fs.ErrNotExist and names no path", func(t *testing.T) {
		dir := mkdir(t, t.TempDir(), liveID)
		_, err := kirocli.ReadSessionRecord(dir)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("ReadSessionRecord(missing) = %v, want fs.ErrNotExist", err)
		}
		if strings.Contains(err.Error(), liveID) || strings.Contains(err.Error(), kirocli.SessionRecordName) {
			t.Errorf("error %q holds the path", err)
		}
	})
	t.Run("refuses a directory", func(t *testing.T) {
		dir := t.TempDir()
		mkdir(t, dir, kirocli.SessionRecordName)
		_, err := kirocli.ReadSessionRecord(dir)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("ReadSessionRecord(directory) = %v, want a not-regular error", err)
		}
	})
	t.Run("refuses a record that does not decode", func(t *testing.T) {
		dir := t.TempDir()
		writeRecord(t, dir, `{"id":"sess_a/b"}`)
		if _, err := kirocli.ReadSessionRecord(dir); err == nil {
			t.Error("ReadSessionRecord(bad id) = nil, want an error")
		}
	})
}
