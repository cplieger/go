package envx

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cplieger/go/masked"
)

// TestSecret_errors_never_carry_the_KEY_FILE_path pins that KEY_FILE's value
// stays out of every error, whatever the failure: an operator can set KEY_FILE
// to the secret itself, and a log must not hold either (OWASP Logging Cheat
// Sheet, "Data to exclude"; CWE-209). The error names KEY_FILE instead.
func TestSecret_errors_never_carry_the_KEY_FILE_path(t *testing.T) {
	const key Key = "ENVX_LEAK"
	dir := t.TempDir()
	cases := map[string]struct {
		path func(t *testing.T) string
		want error
	}{
		"a secret pasted into KEY_FILE": {
			path: func(*testing.T) string { return "https://discord.com/api/webhooks/1/canary-pasted" },
			want: ErrSecretFilePathRejected,
		},
		"a traversal": {
			path: func(*testing.T) string { return "/run/secrets/../canary-traversal" },
			want: ErrSecretFilePathRejected,
		},
		"an absent file": {
			path: func(*testing.T) string { return filepath.Join(dir, "canary-absent") },
			want: ErrSecretFileUnreadable,
		},
		"a directory": {
			path: func(t *testing.T) string {
				p := filepath.Join(dir, "canary-dir")
				if err := os.Mkdir(p, 0o700); err != nil {
					t.Fatal(err)
				}
				return p
			},
			want: ErrSecretFileUnreadable,
		},
		"a file over the size limit": {
			path: func(t *testing.T) string {
				return writeSecretFile(t, dir, "canary-big", strings.Repeat("s", maxSecretFileSize+1))
			},
			want: ErrSecretFileTooLarge,
		},
		"a blank file": {
			path: func(t *testing.T) string { return writeSecretFile(t, dir, "canary-blank", " \n") },
			want: ErrBlankSecretFile,
		},
	}
	if fifo := filepath.Join(dir, "canary-fifo"); mkfifoForTest(fifo) == nil {
		cases["a FIFO"] = struct {
			path func(t *testing.T) string
			want error
		}{path: func(*testing.T) string { return fifo }, want: ErrSecretFileUnreadable}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv(string(key), "canary-env-value")
			t.Setenv(string(secretFileKey(key)), tc.path(t))

			v, err := Secret(key)
			assertSecretErr(t, err, tc.want)
			assertErrorOmits(t, err, "canary-")
			if err != nil && !strings.Contains(err.Error(), "ENVX_LEAK_FILE") {
				t.Errorf("err = %q, want it to name ENVX_LEAK_FILE", err)
			}
			if !v.IsZero() {
				t.Error("value is not the zero Secret on an error")
			}
		})
	}
}

// TestSecret_grown_file_error_carries_no_path covers the one failure that needs
// the stat hook: a file that grows past the limit between the stat and the read.
func TestSecret_grown_file_error_carries_no_path(t *testing.T) {
	path := writeSecretFile(t, t.TempDir(), "canary-grows", "small")
	secretStatHook = func() {
		if err := os.WriteFile(path, make([]byte, maxSecretFileSize+1), 0o600); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { secretStatHook = nil })
	t.Setenv("ENVX_LEAK_FILE", path)

	_, err := Secret("ENVX_LEAK")
	assertSecretErr(t, err, ErrSecretFileGrew)
	assertErrorOmits(t, err, "canary-")
}

// errFakeIO is a reason envx does not recognize, so it must not be kept.
var errFakeIO = errors.New("fake input/output fault")

// errnoFixture and errnoFixture2 are numeric errnos no platform's Errno.Is
// matches to a standard reason, so on every GOOS the sanitizer keeps exactly
// the Errno. A named errno is no portable fixture: on Plan 9 syscall.EIO is a
// syscall.ErrorString, whose text the sanitizer drops
// (https://go.dev/src/syscall/errors_plan9.go).
const (
	errnoFixture  = syscall.Errno(0x7e57)
	errnoFixture2 = syscall.Errno(0x7e58)
)

// enoentKept is what envx keeps of syscall.ENOENT: the Errno, or on Plan 9,
// where ENOENT is a syscall.ErrorString, the fs.ErrNotExist its Is method
// matches (https://go.dev/src/syscall/syscall_plan9.go).
func enoentKept() []error {
	if runtime.GOOS == "plan9" {
		return []error{fs.ErrNotExist}
	}
	return []error{syscall.ENOENT}
}

// canaryFile is the one-component KEY_FILE the injected tests open, which the
// path rule accepts on every platform.
const canaryFile = "canary-token"

// injectedSecret resolves ENVX_OS through o, with KEY set so a fall-through
// to KEY would show, and KEY_FILE naming canaryFile.
func injectedSecret(o *fakeOpener) (masked.Secret, SecretSource, error) {
	if o.files == nil {
		o.files = fstest.MapFS{canaryFile: {Data: []byte("s3cret\n")}}
	}
	env := map[string]string{"ENVX_OS": "canary-env-value", "ENVX_OS_FILE": canaryFile}
	v, src, _, err := Source{Lookup: mapLookup(env), Open: o.Open}.SecretWithSource("ENVX_OS")
	return v, src, err
}

// TestSecret_OS_refusal_names_the_step_and_the_bare_reason pins an OS refusal's
// error: the step envx ran and the reason, as "open: permission denied",
// matched by errors.Is, with nothing else of the opener's error kept. A
// *fs.PathError (https://pkg.go.dev/io/fs#PathError) names the path, and any
// other error can name it in its text or its fields, so envx keeps only the
// standard reasons and a syscall.Errno, which carry neither.
func TestSecret_OS_refusal_names_the_step_and_the_bare_reason(t *testing.T) {
	pathErr := func(op string, reason error) func(string) error {
		return func(n string) error { return &fs.PathError{Op: op, Path: n, Err: reason} }
	}
	failRead := func(reason error) func(string, []byte) (int, error) {
		return func(n string, _ []byte) (int, error) { return 0, &fs.PathError{Op: "read", Path: n, Err: reason} }
	}
	for caseName, tc := range map[string]struct {
		opener     fakeOpener
		step       string
		reasons    []error // what errors.Is must match, named in this order
		alsoIs     []error // what errors.Is must match through a reason, unnamed
		text       string  // the reason text, when it is not the reasons' own
		wantCloses int
	}{
		"the open is refused": {
			opener: fakeOpener{openErr: pathErr("open", fs.ErrPermission)},
			step:   "open", reasons: []error{fs.ErrPermission},
		},
		"the stat fails with an errno": {
			opener: fakeOpener{statErr: pathErr("stat", errnoFixture)},
			step:   "stat", reasons: []error{errnoFixture}, wantCloses: 1,
		},
		"the read fails with an errno": {
			opener: fakeOpener{read: failRead(errnoFixture)},
			step:   "read", reasons: []error{errnoFixture}, wantCloses: 1,
		},
		"the close fails": {
			opener: fakeOpener{closeErr: &fs.PathError{Op: "close", Path: canaryFile, Err: fs.ErrClosed}},
			step:   "close", reasons: []error{fs.ErrClosed}, wantCloses: 1,
		},
		"an errno that matches a standard reason is named once": {
			opener: fakeOpener{openErr: pathErr("open", syscall.ENOENT)},
			step:   "open", reasons: enoentKept(), alsoIs: []error{fs.ErrNotExist},
		},
		"a joined error keeps every distinct errno": {
			opener: fakeOpener{openErr: func(n string) error {
				return errors.Join(&fs.PathError{Op: "open", Path: n, Err: errnoFixture}, errnoFixture2, errnoFixture)
			}},
			step: "open", reasons: []error{errnoFixture, errnoFixture2},
		},
		"a PathError wrapped in an error that names the path": {
			opener: fakeOpener{openErr: func(n string) error {
				return fmt.Errorf("vault mount %s: %w", n, &fs.PathError{Op: "open", Path: n, Err: fs.ErrNotExist})
			}},
			step: "open", reasons: []error{fs.ErrNotExist},
		},
		"an error that names the path around a standard reason": {
			opener: fakeOpener{openErr: func(n string) error { return fmt.Errorf("mount %s: %w", n, fs.ErrPermission) }},
			step:   "open", reasons: []error{fs.ErrPermission},
		},
		"a SyscallError naming the path": {
			opener: fakeOpener{statErr: func(n string) error {
				return &fs.PathError{Op: "stat", Path: n, Err: &os.SyscallError{Syscall: n, Err: fs.ErrPermission}}
			}},
			step: "stat", reasons: []error{fs.ErrPermission}, wantCloses: 1,
		},
		"a LinkError naming the path": {
			opener: fakeOpener{statErr: func(n string) error {
				return &os.LinkError{Op: "rename", Old: n, New: n + ".new", Err: fs.ErrPermission}
			}},
			step: "stat", reasons: []error{fs.ErrPermission}, wantCloses: 1,
		},
		"a joined error keeps the reason of every branch": {
			opener: fakeOpener{openErr: func(n string) error {
				return errors.Join(&fs.PathError{Op: "open", Path: n, Err: fs.ErrNotExist}, fs.ErrPermission)
			}},
			step: "open", reasons: []error{fs.ErrNotExist, fs.ErrPermission},
		},
		"an unrecognized reason is not kept": {
			opener: fakeOpener{statErr: pathErr("stat", errFakeIO)},
			step:   "stat", text: "unrecognized reason", wantCloses: 1,
		},
		"a PathError with no reason": {
			opener: fakeOpener{openErr: func(n string) error { return &fs.PathError{Op: "open", Path: n} }},
			step:   "open", text: "unrecognized reason",
		},
		"a typed nil whose only method, Error, dereferences it": {
			opener: fakeOpener{openErr: func(string) error { var e *fieldError; return e }},
			step:   "open", text: "unrecognized reason",
		},
	} {
		t.Run(caseName, func(t *testing.T) {
			o := tc.opener
			v, src, err := injectedSecret(&o)
			assertSecretErr(t, err, ErrSecretFileUnreadable)
			if src != SecretSourceFile || !v.IsZero() {
				t.Errorf("(value zero, source) = (%v, %q), want (true, %q)", v.IsZero(), src, SecretSourceFile)
			}
			texts := []string{}
			for _, r := range tc.reasons {
				if !errors.Is(err, r) {
					t.Errorf("err = %v, want errors.Is %v", err, r)
				}
				texts = append(texts, r.Error())
			}
			for _, r := range tc.alsoIs {
				if !errors.Is(err, r) {
					t.Errorf("err = %v, want errors.Is %v", err, r)
				}
			}
			if tc.text != "" {
				texts = append(texts, tc.text)
			}
			want := "secret ENVX_OS from ENVX_OS_FILE: secret file could not be read: " + tc.step + ": " + strings.Join(texts, ", ")
			if err == nil || err.Error() != want {
				t.Errorf("err = %v, want %q", err, want)
			}
			if errors.Is(err, errFakeIO) {
				t.Errorf("err = %v keeps an unrecognized reason", err)
			}
			assertErrorOmits(t, err, "canary-")
			if o.closes != tc.wantCloses {
				t.Errorf("closes = %d, want %d: every file opened is closed", o.closes, tc.wantCloses)
			}
		})
	}
}

// fieldError's Error reads a field, so a nil *fieldError is the typed-nil error
// of https://go.dev/doc/faq#nil_error; it has no Is and no Unwrap.
type fieldError struct{ msg string }

func (e *fieldError) Error() string { return e.msg }

// partialReadError is an opener's read error holding the bytes it read in a
// field and printing them under %+v, as a custom error may.
type partialReadError struct{ Partial []byte }

func (e *partialReadError) Error() string { return "read failed" }

func (e *partialReadError) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('+') {
		fmt.Fprintf(f, "read failed after %q", e.Partial)
		return
	}
	fmt.Fprint(f, e.Error())
}

// TestSecret_injected_failure_keeps_no_upstream_error pins that no error an
// opener or its file returns survives into envx's: not its text, its fields,
// its Format method, nor its type for errors.As (OWASP Logging Cheat Sheet,
// "Data to exclude"; CWE-209). A *MissingError under a present KEY_FILE would
// read as an absent secret, the fall-through a configured KEY_FILE must never
// take. The file bytes are a canary a message cannot otherwise contain.
func TestSecret_injected_failure_keeps_no_upstream_error(t *testing.T) {
	for name, tc := range map[string]struct {
		opener fakeOpener
		canary string
		never  func(error) bool // reports that the upstream error is reachable
	}{
		"a MissingError under the PathError": {
			opener: fakeOpener{openErr: func(n string) error {
				return &fs.PathError{Op: "open", Path: n, Err: &MissingError{Key: "ENVX_OS"}}
			}},
			canary: "canary-",
			never:  func(err error) bool { _, ok := errors.AsType[*MissingError](err); return ok },
		},
		"a hex decoder's error naming a file byte": {
			opener: fakeOpener{read: func(string, []byte) (int, error) {
				_, err := hex.DecodeString("#0")
				return 0, err
			}},
			canary: "#",
			never:  func(err error) bool { _, ok := errors.AsType[hex.InvalidByteError](err); return ok },
		},
		"a typed field and a Format method holding the bytes read": {
			opener: fakeOpener{read: func(string, []byte) (int, error) {
				return 0, &partialReadError{Partial: []byte("canary-partial")}
			}},
			canary: "canary-",
			never:  func(err error) bool { _, ok := errors.AsType[*partialReadError](err); return ok },
		},
		"a partial read then a failure": {
			opener: fakeOpener{read: func(n string, p []byte) (int, error) {
				return copy(p, "canary-partial"), &fs.PathError{Op: "read", Path: n, Err: syscall.EIO}
			}},
			canary: "canary-",
			never:  func(err error) bool { _, ok := errors.AsType[*fs.PathError](err); return ok },
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := tc.opener
			v, src, err := injectedSecret(&o)
			assertSecretErr(t, err, ErrSecretFileUnreadable)
			if src != SecretSourceFile || !v.IsZero() {
				t.Errorf("(value zero, source) = (%v, %q), want (true, %q)", v.IsZero(), src, SecretSourceFile)
			}
			if tc.never(err) {
				t.Errorf("err = %v: errors.As reaches the opener's error", err)
			}
			assertErrorOmits(t, err, tc.canary)
		})
	}
}

// TestSecret_close_failure_discards_the_content pins the close as part of the
// read: an opener may only verify the content when the file closes, so a
// failed close returns no secret, and an earlier failure is the one reported.
func TestSecret_close_failure_discards_the_content(t *testing.T) {
	closeErr := &fs.PathError{Op: "close", Path: canaryFile, Err: fs.ErrClosed}
	for name, tc := range map[string]struct {
		opener fakeOpener
		want   string
	}{
		"a close failure after a good read": {
			opener: fakeOpener{closeErr: io.ErrUnexpectedEOF},
			want:   "close: unrecognized reason",
		},
		"a read failure wins over the close failure": {
			opener: fakeOpener{
				read: func(n string, _ []byte) (int, error) {
					return 0, &fs.PathError{Op: "read", Path: n, Err: fs.ErrPermission}
				},
				closeErr: closeErr,
			},
			want: "read: permission denied",
		},
		"a stat failure wins over the close failure": {
			opener: fakeOpener{
				statErr:  func(n string) error { return &fs.PathError{Op: "stat", Path: n, Err: fs.ErrPermission} },
				closeErr: closeErr,
			},
			want: "stat: permission denied",
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := tc.opener
			v, src, err := injectedSecret(&o)
			assertSecretErr(t, err, ErrSecretFileUnreadable)
			if !v.IsZero() || src != SecretSourceFile {
				t.Errorf("(value zero, source) = (%v, %q), want (true, %q)", v.IsZero(), src, SecretSourceFile)
			}
			if err == nil || !strings.HasSuffix(err.Error(), "secret file could not be read: "+tc.want) {
				t.Errorf("err = %v, want it to end %q", err, tc.want)
			}
			if tc.want != "close: unrecognized reason" && errors.Is(err, fs.ErrClosed) {
				t.Errorf("err = %v carries the close failure too; the earlier failure is the one reported", err)
			}
			if o.closes != 1 {
				t.Errorf("closes = %d, want 1", o.closes)
			}
		})
	}
}

// TestSecret_OS_refusal_from_the_real_filesystem checks the same shape against
// the operating system's own refusal of an absent file. Only the step and
// fs.ErrNotExist are portable: the reason text is the platform's, and on Plan 9
// the error os.Open wraps is a string that can name the file, which envx drops.
func TestSecret_OS_refusal_from_the_real_filesystem(t *testing.T) {
	p := filepath.Join(t.TempDir(), "canary-absent")
	t.Setenv("ENVX_OS", "from-env")
	t.Setenv("ENVX_OS_FILE", p)

	_, err := Secret("ENVX_OS")
	assertSecretErr(t, err, ErrSecretFileUnreadable)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want errors.Is fs.ErrNotExist", err)
	}
	const prefix = "secret ENVX_OS from ENVX_OS_FILE: secret file could not be read: open: "
	if err == nil || !strings.HasPrefix(err.Error(), prefix) || strings.HasSuffix(err.Error(), "unrecognized reason") {
		t.Errorf("err = %v, want %q then the platform's reason", err, prefix)
	}
	assertErrorOmits(t, err, "canary-")
}

// countingError counts the times its Unwrap runs, standing for one node of an
// adapter's error graph however many paths reach it.
type countingError struct {
	unwraps *int
	err     error
}

func (e *countingError) Error() string { return "counted" }

func (e *countingError) Unwrap() error {
	*e.unwraps++
	return e.err
}

// valueJoin is a joined error held by value, so it has no identity to remember:
// every path to a copy reaches a node of its own.
type valueJoin struct{ errs [2]error }

func (e valueJoin) Error() string { return "value join" }

func (e valueJoin) Unwrap() []error { return e.errs[:] }

// selfJoin joins an errno and itself, a cycle errors.Is never leaves.
type selfJoin struct{}

func (e *selfJoin) Error() string { return "self join" }

func (e *selfJoin) Unwrap() []error { return []error{errnoFixture, e} }

// freshChain unwraps to a new error each time, an endless chain with no node
// reached twice.
type freshChain struct{ n int }

func (e *freshChain) Error() string { return "fresh" }

func (e *freshChain) Unwrap() error { return &freshChain{n: e.n + 1} }

// wideJoin is a value error whose Unwrap returns one shared slice holding the
// error itself, so each time a walk reaches it, it offers every entry again.
type wideJoin struct{ errs []error }

func (e wideJoin) Error() string { return "wide join" }

func (e wideJoin) Unwrap() []error { return e.errs }

// TestSecret_reason_walk_is_bounded pins that keeping a refusal's reasons costs
// work bounded by the error graph's distinct nodes, never by its paths, and by
// a fixed budget that counts every reach: errors.Join
// (https://pkg.go.dev/errors#Join) lets an adapter put one error under many
// branches, and errors.Is walks every path, so layers that each join the one
// below twice double the walk per layer. A graph past the budget keeps no
// reason and is still unreadable.
func TestSecret_reason_walk_is_bounded(t *testing.T) {
	const prefix = "secret ENVX_OS from ENVX_OS_FILE: secret file could not be read: open: "
	for _, layers := range []int{1, 4, 16} {
		t.Run(fmt.Sprintf("%d layers over one shared error", layers), func(t *testing.T) {
			unwraps := 0
			var graph error = &countingError{unwraps: &unwraps, err: &fs.PathError{Op: "open", Path: canaryFile, Err: errnoFixture}}
			for range layers {
				graph = errors.Join(graph, graph)
			}
			o := fakeOpener{openErr: func(string) error { return graph }}
			_, _, err := injectedSecret(&o)
			assertSecretErr(t, err, ErrSecretFileUnreadable)
			if want := prefix + errnoFixture.Error(); err == nil || err.Error() != want {
				t.Errorf("err = %v, want %q", err, want)
			}
			if unwraps != 1 {
				t.Errorf("the shared error was unwrapped %d times under %d layers, want once", unwraps, layers)
			}
			assertErrorOmits(t, err, "canary-")
		})
	}

	chain := func(nodes int) error {
		var e error = errnoFixture
		for range nodes - 1 {
			e = fmt.Errorf("canary-wrap: %w", e)
		}
		return e
	}
	tree := func(depth int) error {
		var e error = errnoFixture
		for range depth {
			e = valueJoin{errs: [2]error{e, e}}
		}
		return e
	}
	for name, tc := range map[string]struct {
		graph error
		kept  bool
	}{
		"a chain of exactly the budget keeps its reason": {graph: chain(maxReasonNodes), kept: true},
		"a cycle of pointer errors keeps its reason":     {graph: &selfJoin{}, kept: true},
		"a chain one past the budget keeps none":         {graph: chain(maxReasonNodes + 1)},
		"value joins with a million paths keep none":     {graph: tree(20)},
		"an endless chain of fresh errors keeps none":    {graph: &freshChain{}},
	} {
		t.Run(name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() {
				o := fakeOpener{openErr: func(string) error { return tc.graph }}
				_, _, err := injectedSecret(&o)
				done <- err
			}()
			var err error
			select {
			case err = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the reason walk did not end")
			}
			assertSecretErr(t, err, ErrSecretFileUnreadable)
			want := prefix + "unrecognized reason"
			if tc.kept {
				want = prefix + errnoFixture.Error()
			}
			if err == nil || err.Error() != want {
				t.Errorf("err = %v, want %q", err, want)
			}
			if errors.Is(err, errnoFixture) != tc.kept {
				t.Errorf("errors.Is(err, errno) = %v, want %v", !tc.kept, tc.kept)
			}
		})
	}

	t.Run("a value error offering a wide slice of itself keeps the stack bounded", func(t *testing.T) {
		errs := make([]error, 1<<16)
		wide := wideJoin{errs: errs}
		errs[0] = errnoFixture
		for i := 1; i < len(errs); i++ {
			errs[i] = wide
		}
		var err error
		walk := func() {
			o := fakeOpener{openErr: func(string) error { return wide }}
			_, _, err = injectedSecret(&o)
		}
		if got := bytesAllocatedPerCall(walk); got > 64<<10 {
			t.Errorf("a call allocated %d bytes, want at most %d", got, 64<<10)
		}
		assertSecretErr(t, err, ErrSecretFileUnreadable)
		if want := prefix + "unrecognized reason"; err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
		if errors.Is(err, errnoFixture) {
			t.Error("errors.Is(err, errno) = true, want false")
		}
	})
}

// TestSecret_injected_Open_closes_every_file_it_opened pins that every file a
// Source's opener hands out is closed, on success and on every refusal after
// the open, so an opener holding a handle per file never leaks one.
func TestSecret_injected_Open_closes_every_file_it_opened(t *testing.T) {
	files := fstest.MapFS{
		"token": {Data: []byte("s3cret\n")},
		"blank": {Data: []byte(" \n")},
		"big":   {Data: make([]byte, maxSecretFileSize+1)},
		"dir/x": {Data: []byte("x")},
	}
	for name, want := range map[string]error{
		"token": nil,
		"blank": ErrBlankSecretFile,
		"big":   ErrSecretFileTooLarge,
		"dir":   ErrSecretFileUnreadable,
	} {
		t.Run(name, func(t *testing.T) {
			o := &fakeOpener{files: files}
			src := Source{Lookup: mapLookup(map[string]string{"ENVX_CLOSE_FILE": name}), Open: o.Open}
			v, err := src.Secret("ENVX_CLOSE")
			assertSecretErr(t, err, want)
			if want == nil && v.Reveal() != "s3cret" {
				t.Errorf("Secret = %q, want s3cret", v.Reveal())
			}
			if len(o.names) != 1 || o.closes != 1 {
				t.Errorf("opened %q and closed %d, want one open and one close", o.names, o.closes)
			}
		})
	}
}
