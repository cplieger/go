package kirocli_test

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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
	t.Run("the last duplicate member wins", func(t *testing.T) {
		rec, err := kirocli.DecodeSessionRecord([]byte(`{"id":"sess_first","id":"sess_last"}`))
		if err != nil || rec.ID.String() != "sess_last" {
			t.Errorf("DecodeSessionRecord = %q, %v; want sess_last", rec.ID, err)
		}
	})
	idOnly := map[string]string{
		"null members":         `{"id":"sess_abc","title":null,"_meta":{"kiro":null}}`,
		"title not a string":   `{"id":"sess_abc","title":1}`,
		"paths not a list":     `{"id":"sess_abc","workspacePaths":"/work"}`,
		"meta not an object":   `{"id":"sess_abc","_meta":[]}`,
		"workflow id a number": `{"id":"sess_abc","_meta":{"kiro":{"workflow":{"workflowId":3}}}}`,
	}
	for name, data := range idOnly {
		t.Run("keeps the id with "+name, func(t *testing.T) {
			rec, err := kirocli.DecodeSessionRecord([]byte(data))
			if err != nil || rec.ID.String() != "sess_abc" || rec.Title != "" || rec.WorkflowID != "" || rec.WorkspacePaths != nil {
				t.Errorf("DecodeSessionRecord(%s) = %+v, %v; want only the id", data, rec, err)
			}
		})
	}
	t.Run("a wrong-typed member costs only its field", func(t *testing.T) {
		rec, err := kirocli.DecodeSessionRecord([]byte(`{"id":"sess_abc","title":"kept","workspacePaths":[1]}`))
		if err != nil || rec.Title != "kept" || rec.WorkspacePaths != nil {
			t.Errorf("DecodeSessionRecord = %+v, %v; want the title and no paths", rec, err)
		}
	})
	refuse := map[string]string{
		"not json":            `{`,
		"an array":            `["sess_abc"]`,
		"null":                `null`,
		"no id":               `{"title":"t"}`,
		"id in another case":  `{"ID":"sess_abc"}`,
		"id not a string":     `{"id":7}`,
		"id outside the gate": `{"id":"sess_../escape"}`,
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
	ctx := t.Context()
	t.Run("reads the record", func(t *testing.T) {
		dir := t.TempDir()
		writeRecord(t, dir, `{"id":"`+liveID+`"}`)
		rec, err := kirocli.ReadSessionRecord(ctx, dir)
		if err != nil || rec.ID.String() != liveID {
			t.Errorf("ReadSessionRecord = %q, %v; want %q", rec.ID, err, liveID)
		}
	})
	t.Run("reads a record of exactly the bound", func(t *testing.T) {
		dir := t.TempDir()
		head := `{"id":"sess_abc"}`
		writeRecord(t, dir, head+strings.Repeat(" ", kirocli.MaxSessionRecordBytes-len(head)))
		if _, err := kirocli.ReadSessionRecord(ctx, dir); err != nil {
			t.Errorf("ReadSessionRecord(at the bound) = %v, want nil", err)
		}
	})
	t.Run("refuses a record over the bound", func(t *testing.T) {
		dir := t.TempDir()
		head := `{"id":"sess_abc"}`
		writeRecord(t, dir, head+strings.Repeat(" ", kirocli.MaxSessionRecordBytes-len(head)+1))
		if _, err := kirocli.ReadSessionRecord(ctx, dir); err == nil {
			t.Error("ReadSessionRecord(over the bound) = nil, want an error")
		}
	})
	t.Run("a missing record matches fs.ErrNotExist and names no path", func(t *testing.T) {
		dir := mkdir(t, t.TempDir(), liveID)
		_, err := kirocli.ReadSessionRecord(ctx, dir)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("ReadSessionRecord(missing) = %v, want fs.ErrNotExist", err)
		}
		if strings.Contains(err.Error(), liveID) || strings.Contains(err.Error(), kirocli.SessionRecordName) {
			t.Errorf("error %q holds the path", err)
		}
	})
	t.Run("a missing session directory matches fs.ErrNotExist and names no path", func(t *testing.T) {
		_, err := kirocli.ReadSessionRecord(ctx, filepath.Join(t.TempDir(), liveID))
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("ReadSessionRecord(missing dir) = %v, want fs.ErrNotExist", err)
		}
		if strings.Contains(err.Error(), liveID) {
			t.Errorf("error %q holds the path", err)
		}
	})
	t.Run("refuses a session directory that is a file", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), liveID)
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := kirocli.ReadSessionRecord(ctx, p); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("ReadSessionRecord(file) = %v, want a not-a-directory error", err)
		}
	})
	t.Run("refuses a relative session directory", func(t *testing.T) {
		if _, err := kirocli.ReadSessionRecord(ctx, liveID); err == nil {
			t.Error("ReadSessionRecord(relative) = nil, want an error")
		}
	})
	t.Run("refuses a directory record", func(t *testing.T) {
		dir := t.TempDir()
		mkdir(t, dir, kirocli.SessionRecordName)
		_, err := kirocli.ReadSessionRecord(ctx, dir)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("ReadSessionRecord(directory) = %v, want a not-regular error", err)
		}
	})
	t.Run("refuses a record that does not decode", func(t *testing.T) {
		dir := t.TempDir()
		writeRecord(t, dir, `{"id":"sess_a/b"}`)
		if _, err := kirocli.ReadSessionRecord(ctx, dir); err == nil {
			t.Error("ReadSessionRecord(bad id) = nil, want an error")
		}
	})
	t.Run("a canceled context is the context's error", func(t *testing.T) {
		dir := t.TempDir()
		writeRecord(t, dir, `{"id":"sess_abc"}`)
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, err := kirocli.ReadSessionRecord(canceled, dir)
		if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), dir) {
			t.Errorf("ReadSessionRecord(canceled) = %v, want context.Canceled without the path", err)
		}
	})
}

// refused asserts a refusal that is not fs.ErrNotExist and names no path below the cleaned dir.
func refused(t *testing.T, dir string) {
	t.Helper()
	_, err := kirocli.ReadSessionRecord(t.Context(), dir)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadSessionRecord = %v, want a refusal that is not fs.ErrNotExist", err)
	}
	if strings.Contains(err.Error(), filepath.Clean(dir)) {
		t.Errorf("error %q holds the path", err)
	}
}

func TestReadSessionRecord_links(t *testing.T) {
	t.Run("refuses a link to a regular file", func(t *testing.T) {
		dir, target := t.TempDir(), t.TempDir()
		writeRecord(t, target, `{"id":"sess_abc"}`)
		if err := os.Symlink(filepath.Join(target, kirocli.SessionRecordName), filepath.Join(dir, kirocli.SessionRecordName)); err != nil {
			t.Fatal(err)
		}
		refused(t, dir)
	})
	t.Run("refuses a link to nothing", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, kirocli.SessionRecordName)); err != nil {
			t.Fatal(err)
		}
		refused(t, dir)
	})
	t.Run("refuses a linked session directory", func(t *testing.T) {
		target := t.TempDir()
		writeRecord(t, target, `{"id":"sess_abc"}`)
		dir := filepath.Join(t.TempDir(), "sess_abc")
		if err := os.Symlink(target, dir); err != nil {
			t.Fatal(err)
		}
		// The kernel follows a link before a trailing "/" or "/.", so each spelling must be refused too.
		for _, tc := range []struct{ name, suffix string }{
			{"bare", ""},
			{"trailing slash", "/"},
			{"trailing dot", "/."},
			{"trailing dot slash", "/./"},
		} {
			t.Run(tc.name, func(t *testing.T) { refused(t, dir+tc.suffix) })
		}
	})
}

func TestReadSessionRecord_refusesFIFOWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, kirocli.SessionRecordName), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	refused(t, dir)
}

func TestReadSessionRecord_refusesSocket(t *testing.T) {
	// A short directory keeps the socket path under the sun_path limit.
	dir, err := os.MkdirTemp("/tmp", "kc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, kirocli.SessionRecordName))
	if err != nil {
		t.Skipf("listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	refused(t, dir)
}
