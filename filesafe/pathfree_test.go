package filesafe

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

// secretPath is shaped like a path an operator configures and a log must not
// carry: a mount whose own name is a credential.
const secretPath = "/run/secrets/tok3n-abc123/state.json"

// secretParts are the pieces of secretPath no message may hold, the whole
// path and the two elements that identify the deployment.
var secretParts = []string{secretPath, "/run/secrets", "tok3n-abc123", "state.json"}

// assertPathFree fails when msg holds any part of secretPath.
func assertPathFree(t *testing.T, what, msg string) {
	t.Helper()
	for _, part := range secretParts {
		if strings.Contains(msg, part) {
			t.Errorf("%s = %q, want it free of %q", what, msg, part)
		}
	}
}

// Every error type that refuses a name renders none of it, and FailedName
// gives it back.
func TestTypedErrors_RenderNoNameAndFailedNameGivesItBack(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err  error
		name string
		want string
	}{
		{
			name: "NameError",
			err:  &NameError{name: new(secretPath), Class: ErrUnsafePath, Detail: "not absolute"},
			want: "filesafe: unsafe path: not absolute",
		},
		{
			name: "NameError_with_an_errno",
			err: &NameError{
				name:  new(secretPath),
				Class: ErrSymlinkTarget,
				cause: holdCause(&fs.PathError{Op: "open", Path: secretPath, Err: syscall.ELOOP}),
			},
			want: "filesafe: target is a symlink: too many levels of symbolic links",
		},
		{
			name: "NameError_without_a_class",
			err:  &NameError{name: new(secretPath), Detail: "create parent directory", cause: holdCause(syscall.ENOSPC)},
			want: "filesafe: create parent directory: no space left on device",
		},
		{
			name: "WriteError",
			err: &WriteError{
				Phase: PhaseRename,
				name:  new(secretPath),
				cause: holdCause(&os.LinkError{Op: "rename", Old: secretPath, New: secretPath, Err: syscall.EROFS}),
			},
			want: "filesafe: rename to final path: read-only file system",
		},
		{
			name: "NotRegularError",
			err:  &NotRegularError{name: new(secretPath), Mode: os.ModeNamedPipe | 0o600},
			want: "filesafe: not a regular file (type p---------)",
		},
		{
			name: "ModeTooOpenError",
			err:  &ModeTooOpenError{name: new(secretPath), Mode: 0o755},
			want: "filesafe: mode grants group or other access (mode 0755)",
		},
		{
			name: "NotDirectoryError",
			err:  &NotDirectoryError{name: new(secretPath), Mode: 0o600},
			want: "filesafe: not a directory (type regular file)",
		},
		{
			name: "NotOwnedError",
			err:  &NotOwnedError{name: new(secretPath), Owner: 1000, EUID: 0},
			want: "filesafe: not owned by the effective uid: owned by uid 1000, want the effective uid 0; its owner could replace the checked path",
		},
		{
			name: "NotOwnedError_undetermined",
			err:  &NotOwnedError{name: new(secretPath), Owner: -1, EUID: 0},
			want: "filesafe: not owned by the effective uid: ownership could not be determined",
		},
		{
			name: "ModeNotStoredError",
			err:  &ModeNotStoredError{name: new(secretPath), Requested: 0o600, Stored: 0o644},
			want: "filesafe: filesystem did not store the requested mode: asked for 0600, filesystem stored 0644",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
			assertPathFree(t, "Error()", tt.err.Error())
			if name, ok := FailedName(tt.err); !ok || name != secretPath {
				t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, secretPath)
			}
		})
	}
}

// assertRendersNoPath fails when json.Marshal or any fmt verb of err, of a
// copy of it or of a copy in an unexported field holds any part of
// secretPath: each can walk the struct, the last without calling Format.
func assertRendersNoPath(t *testing.T, err error) {
	t.Helper()
	b, mErr := json.Marshal(err)
	if mErr != nil {
		t.Fatalf("json.Marshal: %v", mErr)
	}
	assertPathFree(t, "json.Marshal", string(b))
	cp := reflect.ValueOf(err).Elem().Interface()
	nested := struct{ held any }{cp}
	for _, verb := range []string{"%s", "%q", "%v", "%+v", "%#v"} {
		assertPathFree(t, verb, fmt.Sprintf(verb, err))
		assertPathFree(t, verb+" of a copy", fmt.Sprintf(verb, cp))
		assertPathFree(t, verb+" of a nested copy", fmt.Sprintf(verb, nested))
	}
}

// No default rendering of a refusal holds its name or its cause, though
// each cause here is a path error naming secretPath.
func TestTypedErrors_MarshalAndGoSyntaxHoldNoName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err  error
		name string
	}{
		{name: "NameError", err: &NameError{
			name: new(secretPath), Class: ErrUnsafePath,
			cause: holdCause(&fs.PathError{Op: "open", Path: secretPath, Err: syscall.ENOSPC}),
		}},
		{name: "WriteError", err: &WriteError{
			Phase: PhaseRename, name: new(secretPath),
			cause: holdCause(&os.LinkError{Op: "rename", Old: secretPath, New: secretPath, Err: syscall.EROFS}),
		}},
		{name: "NotRegularError", err: &NotRegularError{name: new(secretPath), Mode: os.ModeNamedPipe}},
		{name: "ModeTooOpenError", err: &ModeTooOpenError{name: new(secretPath), Mode: 0o755}},
		{name: "NotDirectoryError", err: &NotDirectoryError{name: new(secretPath), Mode: 0o600}},
		{name: "NotOwnedError", err: &NotOwnedError{name: new(secretPath), Owner: 1000, EUID: 0}},
		{name: "ModeNotStoredError", err: &ModeNotStoredError{name: new(secretPath), Requested: 0o600, Stored: 0o644}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertRendersNoPath(t, tt.err)
			if got := tt.err.(interface{ Name() string }).Name(); got != secretPath {
				t.Errorf("Name() = %q, want %q", got, secretPath)
			}
		})
	}
}

// FileTooLargeError is about two byte counts and holds no name, so
// FailedName says so rather than returning an empty one as a name.
func TestFailedName_NoNameInTheChain(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err  error
		name string
	}{
		{name: "FileTooLargeError", err: &FileTooLargeError{Size: 2, Limit: 1}},
		{name: "sentinel", err: ErrUnsafePath},
		{name: "nil", err: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if name, ok := FailedName(tt.err); ok || name != "" {
				t.Errorf("FailedName(%v) = (%q, %v), want (\"\", false)", tt.err, name, ok)
			}
		})
	}
}

// FailedName reaches a name wrapped under another error, since a consumer
// usually holds the error its own layer wrapped.
func TestFailedName_ReachesAWrappedName(t *testing.T) {
	t.Parallel()
	wrapped := &NameError{
		name:   new(secretPath),
		Detail: "open a path component of the name",
		cause:  holdCause(&NameError{name: new("tok3n-abc123"), Class: ErrRaced}),
	}
	if name, ok := FailedName(error(wrapped)); !ok || name != secretPath {
		t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, secretPath)
	}
}

// A NameError keeps both its class and its cause in the chain.
func TestNameError_UnwrapKeepsTheClassAndTheCause(t *testing.T) {
	t.Parallel()
	cause := &fs.PathError{Op: "open", Path: secretPath, Err: syscall.EACCES}
	err := error(&NameError{name: new(secretPath), Class: ErrNotOwned, cause: holdCause(cause)})
	t.Run("class", func(t *testing.T) {
		t.Parallel()
		if !errors.Is(err, ErrNotOwned) {
			t.Errorf("errors.Is(err, ErrNotOwned) = false, want true")
		}
	})
	t.Run("cause", func(t *testing.T) {
		t.Parallel()
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("errors.Is(err, fs.ErrPermission) = false, want true")
		}
	})
	t.Run("errno", func(t *testing.T) {
		t.Parallel()
		var errno syscall.Errno
		if !errors.As(err, &errno) || errno != syscall.EACCES {
			t.Errorf("errors.As(err, &errno) = %v, want EACCES", errno)
		}
	})
	t.Run("path_error", func(t *testing.T) {
		t.Parallel()
		if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe != cause {
			t.Errorf("errors.As(err, &pathError) = %v, want the cause", pe)
		}
	})
}

// A write refused before its temp exists carries the destination on
// NameError.Name, and the message names neither it nor the directory.
func TestWrite_RelativePathRefusalCarriesTheName(t *testing.T) {
	t.Parallel()
	rel := "run/secrets/tok3n-abc123/state.json"
	_, err := WriteFile(t.Context(), rel, []byte("x"))
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("WriteFile(relative) = %v, want ErrUnsafePath", err)
	}
	ne, ok := errors.AsType[*NameError](err)
	if !ok {
		t.Fatalf("WriteFile(relative) = %v, want a *NameError", err)
	}
	if ne.Name() != rel {
		t.Errorf("NameError.Name = %q, want %q", ne.Name(), rel)
	}
	if want := "filesafe: unsafe path: not absolute"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if name, ok := FailedName(err); !ok || name != rel {
		t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, rel)
	}
}

// A symlink where a directory belongs is refused with the link's name on the
// error and out of the message.
func TestSyncDir_SymlinkRefusalCarriesTheName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	link := filepath.Join(dir, "tok3n-abc123")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	_, err := SyncDir(link)
	if !errors.Is(err, ErrSymlinkTarget) {
		t.Fatalf("SyncDir(symlink) = %v, want ErrSymlinkTarget", err)
	}
	if want := "filesafe: target is a symlink"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if name, ok := FailedName(err); !ok || name != link {
		t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, link)
	}
}

// A write into a missing parent fails at PhaseTempCreate with the
// destination on WriteError.Name, the OS reason in the message and no path
// anywhere in it.
func TestWriteFile_MissingParentNamesNoPath(t *testing.T) {
	t.Parallel()
	dest := filepath.Join(t.TempDir(), "tok3n-abc123", "state.json")
	_, err := WriteFile(t.Context(), dest, []byte("x"))
	we, ok := errors.AsType[*WriteError](err)
	if !ok {
		t.Fatalf("WriteFile(missing parent) = %v, want a *WriteError", err)
	}
	if we.Phase != PhaseTempCreate || we.Name() != dest {
		t.Errorf("WriteError = {Phase: %v, Name: %q}, want {%v, %q}", we.Phase, we.Name(), PhaseTempCreate, dest)
	}
	if want := "filesafe: create temp file: " + syscall.ENOENT.Error(); err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if !strings.Contains(dest, "tok3n-abc123") {
		t.Fatalf("destination %q no longer holds the credential-shaped element", dest)
	}
	if strings.Contains(err.Error(), "tok3n-abc123") || strings.Contains(err.Error(), "state.json") {
		t.Errorf("message = %q, want it free of the destination's elements", err.Error())
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("errors.Is(err, fs.ErrNotExist) = false, want true")
	}
}

// A failed rename keeps fs.ErrPermission and the errno reachable while the
// message holds the phase and the OS reason alone. It injects the package's
// rename seam, so it runs serially.
func TestWriteFile_RenameFailureKeepsTheCauseReachable(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "tok3n-abc123.json")
	orig := rootRename
	t.Cleanup(func() { rootRename = orig })
	rootRename = func(_ *os.Root, oldname, newname string) error {
		return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: syscall.EACCES}
	}
	_, err := WriteFile(t.Context(), dest, []byte("x"))
	we, ok := errors.AsType[*WriteError](err)
	if !ok {
		t.Fatalf("WriteFile with a refused rename = %v, want a *WriteError", err)
	}
	if we.Phase != PhaseRename || we.Name() != dest {
		t.Errorf("WriteError = {Phase: %v, Name: %q}, want {%v, %q}", we.Phase, we.Name(), PhaseRename, dest)
	}
	if want := "filesafe: rename to final path: " + syscall.EACCES.Error(); err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "tok3n-abc123") {
		t.Errorf("message = %q, want it free of the destination's elements", err.Error())
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("errors.Is(err, fs.ErrPermission) = false, want true")
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) || errno != syscall.EACCES {
		t.Errorf("errors.As(err, &errno) = %v, want EACCES", errno)
	}
	if name, ok := FailedName(err); !ok || name != dest {
		t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, dest)
	}
}

// osReason reads the errno out of whatever wraps it and answers "" for an
// error the operating system did not give.
func TestOsReason_ErrnoOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err  error
		name string
		want string
	}{
		{name: "bare_errno", err: syscall.ENOSPC, want: syscall.ENOSPC.Error()},
		{
			name: "path_error",
			err:  &fs.PathError{Op: "open", Path: secretPath, Err: syscall.EACCES},
			want: syscall.EACCES.Error(),
		},
		{
			name: "link_error",
			err:  &os.LinkError{Op: "rename", Old: secretPath, New: secretPath, Err: syscall.EXDEV},
			want: syscall.EXDEV.Error(),
		},
		{name: "no_errno", err: errors.New("disk gone"), want: ""},
		{name: "nil", err: nil, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := osReason(tt.err); got != tt.want {
				t.Errorf("osReason(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}

// A missing credential-shaped directory is refused through the typed surface
// on both SyncDir forms: the message carries the operation and the operating
// system's reason, FailedName gives the name back, and the native cause stays
// reachable for errors.Is and errors.As.
func TestSyncDir_MissingNameNamesNoPath(t *testing.T) {
	t.Parallel()
	t.Run("absolute", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "tok3n-abc123")
		want := "filesafe: sync the directory: " + lookupReason(t, dir)
		_, err := SyncDir(dir)
		if err == nil {
			t.Fatal("SyncDir(missing) = nil, want an error")
		}
		if err.Error() != want {
			t.Errorf("message = %q, want %q", err.Error(), want)
		}
		assertPathFree(t, "SyncDir(missing)", err.Error())
		if name, ok := FailedName(err); !ok || name != dir {
			t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, dir)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("errors.Is(err, fs.ErrNotExist) = false, want true")
		}
		if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != dir {
			t.Errorf("errors.As(err, &pathError) = %v, want one naming %s", pe, dir)
		}
	})
	t.Run("in_root", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		want := "filesafe: sync the directory: " + lookupReason(t, filepath.Join(dir, "tok3n-abc123"))
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		_, err = SyncDirInRoot(root, "tok3n-abc123")
		if err == nil {
			t.Fatal("SyncDirInRoot(missing) = nil, want an error")
		}
		if err.Error() != want {
			t.Errorf("message = %q, want %q", err.Error(), want)
		}
		assertPathFree(t, "SyncDirInRoot(missing)", err.Error())
		if name, ok := FailedName(err); !ok || name != "tok3n-abc123" {
			t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, "tok3n-abc123")
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("errors.Is(err, fs.ErrNotExist) = false, want true")
		}
	})
}

// A WithMkdirAll write whose parent chain runs into a regular file is refused
// with this package's own words, the destination's elements out of the
// message and the ancestor the chain stopped at on the error.
func TestWriteFile_MkdirAllRefusalNamesNoPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blocker := filepath.Join(dir, "tok3n-abc123")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := WriteFile(t.Context(), filepath.Join(blocker, "state.json"), []byte("x"), WithMkdirAll(true))
	if err == nil {
		t.Fatal("WriteFile(WithMkdirAll, through a file) = nil, want an error")
	}
	if want := "filesafe: create parent directory: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("message = %q, want it to start with %q", err.Error(), want)
	}
	assertPathFree(t, "WriteFile(WithMkdirAll, through a file)", err.Error())
	if name, ok := FailedName(err); !ok || name != blocker {
		t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, blocker)
	}
	if !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("errors.Is(err, ENOTDIR) = false, want true")
	}
	if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != blocker {
		t.Errorf("errors.As(err, &pathError) = %v, want one naming %s", pe, blocker)
	}
}

// lookupReason is the errno text an independent failed lookup of path gives,
// so an expected message follows the platform's own wording for the errno.
func lookupReason(t *testing.T, path string) string {
	t.Helper()
	_, err := os.Lstat(path)
	errno, ok := errors.AsType[syscall.Errno](err)
	if !ok {
		t.Fatalf("os.Lstat(%q) = %v, want a failure carrying a syscall.Errno", path, err)
	}
	return errno.Error()
}

// assertNamedCause is the contract every later operation keeps: the message
// renders no part of the name, FailedName gives it back, and the cause stays
// matchable.
func assertNamedCause(t *testing.T, what string, err error, name string, cause error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s = nil, want an error", what)
	}
	assertPathFree(t, what, err.Error())
	if got, ok := FailedName(err); !ok || got != name {
		t.Errorf("%s: FailedName() = (%q, %v), want (%q, true)", what, got, ok, name)
	}
	if !errors.Is(err, cause) {
		t.Errorf("%s = %v, want it to match %v", what, err, cause)
	}
}

// The PendingFile methods that stage data name the destination, not the
// staging file and its directory, once the descriptor is gone.
func TestPathFree_PendingFileStagingMethods(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]func(*PendingFile) error{
		"Write":       func(p *PendingFile) error { _, err := p.Write([]byte("x")); return err },
		"WriteString": func(p *PendingFile) error { _, err := p.WriteString("x"); return err },
		"ReadFrom":    func(p *PendingFile) error { _, err := p.ReadFrom(strings.NewReader("x")); return err },
		"Truncate":    func(p *PendingFile) error { return p.Truncate(0) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "tok3n-abc123")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(dir, "state.json")
			p, err := NewPendingFile(t.Context(), dest)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = p.Cleanup() })
			_ = p.File.Close()
			err = call(p)
			assertNamedCause(t, "PendingFile."+name+" after its descriptor closed", err, dest, fs.ErrClosed)
			if _, ok := errors.AsType[*fs.PathError](err); !ok {
				t.Errorf("PendingFile.%s = %v, want the *fs.PathError in the chain", name, err)
			}
		})
	}
}

// readBoundedClosedFile hands ReadBoundedFile a descriptor that is already
// closed and returns the path it was opened on with the refusal. The sentinel
// underneath is the standard library's and differs by platform, so only the
// unix build asserts it (pathfree_unix_test.go).
func readBoundedClosedFile(t *testing.T) (string, error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	_, err = ReadBoundedFile(t.Context(), f, 16)
	return path, err
}

// ReadBoundedFile names the file it was handed by its own name.
func TestPathFree_ReadBoundedFileClosedFile(t *testing.T) {
	t.Parallel()
	path, err := readBoundedClosedFile(t)
	if err == nil {
		t.Fatal("ReadBoundedFile(closed) = nil, want an error")
	}
	assertPathFree(t, "ReadBoundedFile(closed)", err.Error())
	if name, ok := FailedName(err); !ok || name != path {
		t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, path)
	}
}

// Both probes report a phase failure in ProbeResult.Err without the
// directory in its message, at the create and the mkdir phases alike.
func TestPathFree_Probes(t *testing.T) {
	t.Parallel()
	t.Run("ProbeWritable_create", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "tok3n-abc123")
		res, err := ProbeWritable(t.Context(), dir)
		if err != nil || res.Phase != ProbePhaseCreate {
			t.Fatalf("ProbeWritable(missing) = %+v, %v; want ProbePhaseCreate", res, err)
		}
		assertNamedCause(t, "ProbeWritable(missing).Err", res.Err, dir, fs.ErrNotExist)
	})
	t.Run("ProbeWritableInRoot_create", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		root, err := os.OpenRoot(base)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		res, err := ProbeWritableInRoot(t.Context(), root, "tok3n-abc123")
		if err != nil || res.Phase != ProbePhaseCreate {
			t.Fatalf("ProbeWritableInRoot(missing) = %+v, %v; want ProbePhaseCreate", res, err)
		}
		assertNamedCause(t, "ProbeWritableInRoot(missing).Err", res.Err, filepath.Join(base, "tok3n-abc123"), fs.ErrNotExist)
		if _, ok := errors.AsType[*WriteError](res.Err); !ok {
			t.Errorf("ProbeWritableInRoot(missing).Err = %v, want the *WriteError kept in the chain", res.Err)
		}
	})
	t.Run("ProbeWritable_mkdir", func(t *testing.T) {
		t.Parallel()
		blocker := filepath.Join(t.TempDir(), "tok3n-abc123")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(blocker, "state.json")
		res, err := ProbeWritable(t.Context(), dir, WithMkdirAll(true))
		if err != nil || res.Phase != ProbePhaseMkdir {
			t.Fatalf("ProbeWritable(through a file) = %+v, %v; want ProbePhaseMkdir", res, err)
		}
		assertNamedCause(t, "ProbeWritable(through a file).Err", res.Err, dir, syscall.ENOTDIR)
	})
	t.Run("ProbeWritableInRoot_mkdir", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		if err := os.WriteFile(filepath.Join(base, "tok3n-abc123"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		name := filepath.Join("tok3n-abc123", "state.json")
		res, err := ProbeWritableInRoot(t.Context(), root, name, WithMkdirAll(true))
		if err != nil || res.Phase != ProbePhaseMkdir {
			t.Fatalf("ProbeWritableInRoot(through a file) = %+v, %v; want ProbePhaseMkdir", res, err)
		}
		assertNamedCause(t, "ProbeWritableInRoot(through a file).Err", res.Err, filepath.Join(base, name), syscall.ENOTDIR)
	})
}
