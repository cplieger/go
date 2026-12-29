package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
	"testing"
)

func TestWritePhase_String(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		want  string
		phase WritePhase
	}{
		{"create", "create temp file", PhaseTempCreate},
		{"write", "write temp file", PhaseTempWrite},
		{"chmod", "chmod temp file", PhaseTempChmod},
		{"sync", "sync temp file", PhaseTempSync},
		{"close", "close temp file", PhaseTempClose},
		{"rename", "rename to final path", PhaseRename},
		{"zero_is_unknown", "unknown phase", WritePhase(0)},
		{"out_of_range_is_unknown", "unknown phase", WritePhase(99)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.phase.String(); got != tt.want {
				t.Errorf("WritePhase(%d).String() = %q, want %q", int(tt.phase), got, tt.want)
			}
		})
	}
}

func TestWriteError_Unwrap_PreservesChain(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("underlying io failure")
	we := &WriteError{Phase: PhaseTempWrite, cause: holdCause(sentinel)}
	if !errors.Is(we, sentinel) {
		t.Errorf("errors.Is(WriteError, sentinel) = false, want true")
	}
	if got := we.Unwrap(); got != sentinel {
		t.Errorf("WriteError.Unwrap() = %v, want %v", got, sentinel)
	}
}

func TestPlatformSentinels_Messages(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err  error
		name string
		want string
	}{
		{ErrFileBusy, "file_busy", "filesafe: target in use or access denied"},
		{ErrModeUnsupported, "mode_unsupported", "filesafe: file modes are not supported on this platform"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestErrFileBusy_MatchesThroughWriteError(t *testing.T) {
	t.Parallel()
	cause := errors.New("sharing violation")
	err := error(&WriteError{
		Phase: PhaseRename,
		cause: holdCause(fmt.Errorf("%w: %d attempts: %w", ErrFileBusy, 7, cause)),
	})
	t.Run("sentinel", func(t *testing.T) {
		t.Parallel()
		if !errors.Is(err, ErrFileBusy) {
			t.Errorf("errors.Is(%v, ErrFileBusy) = false, want true", err)
		}
	})
	t.Run("cause", func(t *testing.T) {
		t.Parallel()
		if !errors.Is(err, cause) {
			t.Errorf("errors.Is(%v, cause) = false, want true", err)
		}
	})
	t.Run("phase", func(t *testing.T) {
		t.Parallel()
		var we *WriteError
		if !errors.As(err, &we) || we.Phase != PhaseRename {
			t.Errorf("errors.As(%v) phase = %v, want %v", err, we, PhaseRename)
		}
	})
	t.Run("distinct_from_mode_unsupported", func(t *testing.T) {
		t.Parallel()
		if errors.Is(err, ErrModeUnsupported) {
			t.Errorf("errors.Is(%v, ErrModeUnsupported) = true, want false", err)
		}
	})
}

func TestWriteError_Error_FormatsPhaseAndTheOSReason(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err  error
		name string
		want string
	}{
		{
			name: "errno_through_a_path_error",
			err:  &fs.PathError{Op: "rename", Path: "/run/secrets/tok3n-abc123/state.json", Err: syscall.ENOSPC},
			want: "filesafe: rename to final path: no space left on device",
		},
		{
			name: "bare_errno",
			err:  syscall.EROFS,
			want: "filesafe: rename to final path: read-only file system",
		},
		{
			name: "cause_without_an_errno",
			err:  errors.New("disk gone"),
			want: "filesafe: rename to final path: no operating system reason",
		},
		{
			name: "no_cause",
			err:  nil,
			want: "filesafe: rename to final path: no cause",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			we := &WriteError{Phase: PhaseRename, cause: holdCause(tt.err)}
			if got := we.Error(); got != tt.want {
				t.Errorf("WriteError.Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNameOSErr_WrapsATreeHoldingANamedRefusalWhole(t *testing.T) {
	t.Parallel()
	const secret = "/run/secrets/tok3n-abc123/state.json"
	refusal := &NameError{name: new("state.json"), Class: ErrModeNotStored}
	pe := &fs.PathError{Op: "remove", Path: secret, Err: syscall.ENOTEMPTY}
	tests := []struct {
		in   error
		name string
	}{
		{name: "joined", in: errors.Join(refusal, pe)},
		{name: "wrapped", in: fmt.Errorf("%w: %w", refusal, pe)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := nameOSErr("entry", "remove the level", tt.in)
			if strings.Contains(err.Error(), "tok3n-abc123") {
				t.Errorf("Error() = %q, renders the path", err.Error())
			}
			if got, ok := FailedName(err); !ok || got != "entry" {
				t.Errorf("FailedName = %q, %v; want the entry point's name %q", got, ok, "entry")
			}
			if !errors.Is(err, pe) || !errors.Is(err, ErrModeNotStored) || !errors.Is(err, syscall.ENOTEMPTY) {
				t.Errorf("errors.Is lost a member of %v", tt.in)
			}
		})
	}
	t.Run("own_named_error_passes", func(t *testing.T) {
		t.Parallel()
		named := &NameError{name: new("state.json"), Detail: "remove the level", cause: holdCause(pe)}
		if got := nameOSErr("entry", "detail", named); got != named {
			t.Errorf("nameOSErr(*NameError) = %v, want the same value back", got)
		}
	})
}

func TestCallerPath_KeepsOnlyTheCallersName(t *testing.T) {
	t.Parallel()
	pe := &fs.PathError{Op: "open", Path: "d/", Err: syscall.ENOENT}
	err := callerPath("d", pe)
	if !errors.Is(err, fs.ErrNotExist) || !errors.Is(err, syscall.ENOENT) {
		t.Errorf("errors.Is(callerPath(...), ENOENT) = false, want true")
	}
	got, ok := err.(*fs.PathError)
	if !ok || got.Path != "d" || got.Op != "open" || got.Err != syscall.ENOENT { //nolint:errorlint // the copy itself, with its bare errno, is the contract
		t.Errorf("callerPath = %#v, want &fs.PathError{Op: open, Path: d, Err: ENOENT}", err)
	}
	assertOnlyPath(t, "callerPath", err, "d")
}

// The wrappers name every operating-system failure, one already reduced at
// its source included, and pass anything else through.
func TestNameOSErr_WrapsAReducedCause(t *testing.T) {
	t.Parallel()
	reduced := ReduceOSError(&fs.PathError{Op: "open", Path: "x", Err: fs.ErrClosed})
	for name, tc := range map[string]struct {
		err, match error
		wrap       bool
	}{
		"a path error":     {&fs.PathError{Op: "open", Path: "x", Err: syscall.ENOENT}, syscall.ENOENT, true},
		"a bare errno":     {syscall.EIO, syscall.EIO, true},
		"a reduced cause":  {reduced, fs.ErrClosed, true},
		"a context error":  {context.Canceled, context.Canceled, false},
		"a plain sentinel": {ErrNotRegular, ErrNotRegular, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for wrapName, wrap := range map[string]func(string, string, error) error{"nameOSErr": nameOSErr, "derivedErr": derivedErr} {
				got := wrap("n", "detail", tc.err)
				_, named := got.(*NameError)
				if named != tc.wrap || !errors.Is(got, tc.match) {
					t.Errorf("%s(%v) = %#v, want wrapped %v and %v matched", wrapName, tc.err, got, tc.wrap, tc.match)
				}
			}
		})
	}
}
