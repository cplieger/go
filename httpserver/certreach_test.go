//go:build unix

package httpserver

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/filesafe"
)

// keyFileReach is filesafe's own verdict on the file at path, the reach the
// store's line must carry.
func keyFileReach(t *testing.T, path string) *filesafe.Reach {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	reach, err := filesafe.CheckDataFile(f)
	if err != nil {
		t.Fatalf("CheckDataFile: %v", err)
	}
	return reach
}

// reachableLines is every httpserver.file.reachable line in logs at any
// level, from its level on.
func reachableLines(logs string) []string {
	var out []string
	for line := range strings.Lines(logs) {
		if strings.Contains(line, ` msg=httpserver.file.reachable`) {
			i := strings.Index(line, "level=")
			out = append(out, strings.TrimSpace(line[i:]))
		}
	}
	return out
}

// wantReachable is the line reachableLines renders for name at reach, or
// none when reach is nil.
func wantReachable(name string, reach *filesafe.Reach) []string {
	if reach == nil {
		return nil
	}
	return []string{"level=WARN msg=httpserver.file.reachable file=" + name + " reach=" + `"` + reach.String() + `"`}
}

// TestKeyFileReachIsLoggedNotRefused checks the key-file policy on reach: a
// key file the process owns is read at any mode, and one that others can
// reach, by filesafe's CheckDataFile on the file, gets one Warn naming the
// file and that reach.
func TestKeyFileReachIsLoggedNotRefused(t *testing.T) {
	for _, mode := range []os.FileMode{0o600, 0o640, 0o644, 0o604, 0o400, 0o700} {
		t.Run(mode.String(), func(t *testing.T) {
			d, dir, logs := testKeyDir(t)
			p, b := encodedRoot(t)
			putFile(t, dir, rootFileName, b, mode)
			want := wantReachable(rootFileName, keyFileReach(t, filepath.Join(dir, rootFileName)))
			if runtime.GOOS == "linux" && (mode&0o077 != 0) != (want != nil) {
				t.Fatalf("fixture: filesafe reports %q at %v", want, mode)
			}
			got, err := d.load(t.Context(), rootFileName)
			if err != nil {
				t.Fatalf("load at %v: %v, want the pair", mode, err)
			}
			if fingerprint(got.cert.Raw) != fingerprint(p.cert.Raw) {
				t.Error("load returned another certificate")
			}
			if lines := reachableLines(logs.String()); !slices.Equal(lines, want) {
				t.Errorf("reach lines %q, want %q", lines, want)
			}
		})
	}
}

// TestOpenCertsReadsAReachableRootFile checks that a root file others can
// reach serves as the root, with one line for it on the store's logger.
func TestOpenCertsReadsAReachableRootFile(t *testing.T) {
	f := newCertsFixture(t)
	if err := os.Mkdir(f.keys, 0o700); err != nil {
		t.Fatal(err)
	}
	p, b := encodedRoot(t)
	putFile(t, f.keys, rootFileName, b, 0o640)
	reach := keyFileReach(t, filepath.Join(f.keys, rootFileName))
	if reach == nil {
		t.Fatal("fixture: filesafe reports a 0640 root file as the owner's alone")
	}
	c := f.mustOpen(t)
	if c.RootFingerprint() != fingerprint(p.cert.Raw) {
		t.Error("the store does not serve the root file's root")
	}
	var root []string
	for _, l := range reachableLines(f.logs.String()) {
		if strings.Contains(l, " file="+rootFileName+" ") {
			root = append(root, l)
		}
	}
	if want := wantReachable(rootFileName, reach); !slices.Equal(root, want) {
		t.Errorf("reach lines for %s %q, want %q", rootFileName, root, want)
	}
}

// TestCertsFilesafeLinesGoToTheStoreLogger checks that every line a start
// makes filesafe write goes to CertConfig.Logger and none to slog.Default:
// a found key directory at 0750 gets one filesafe directory warning there,
// and on Linux nothing else, so the public trust bundle's write logs none.
func TestCertsFilesafeLinesGoToTheStoreLogger(t *testing.T) {
	def := &captureMessages{}
	swapDefaultLogger(t, slog.New(def))
	f := newCertsFixture(t)
	if err := os.Mkdir(f.keys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.keys, 0o750); err != nil {
		t.Fatal(err)
	}
	f.mustOpen(t)
	if got := def.snapshot(); len(got) != 0 {
		t.Errorf("slog.Default received %d lines, first %q; want none", len(got), got[0].Message)
	}
	var warns []string
	for line := range strings.Lines(f.logs.String()) {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "filesafe") {
			warns = append(warns, line)
		}
	}
	if n := f.logs.count("filesafe: private directory is not shown owner-only"); n != 1 || !strings.Contains(f.logs.String(), `level=WARN msg="filesafe: private directory`) {
		t.Errorf("%d directory warnings on the store's logger, want 1:\n%s", n, f.logs)
	}
	if runtime.GOOS == "linux" && len(warns) != 1 {
		t.Errorf("filesafe warnings %q, want only the key directory's", warns)
	}
}

// TestTrustBundleModeIsNoCacheCondition checks that a bundle holding the
// right certificates is kept whatever its mode: its mode is the user's.
func TestTrustBundleModeIsNoCacheCondition(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(f.bundle)
	if err != nil {
		t.Fatal(err)
	}
	f.mustOpen(t)
	after, err := os.Stat(f.bundle)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || after.Mode().Perm() != 0o600 {
		t.Errorf("the bundle was written again (same file %v, mode %v), want it kept", os.SameFile(before, after), after.Mode().Perm())
	}
}

// swapKeyDir makes ensureKeyDir create the directory as the store does and
// then put another at its name, as put does with the created path.
func swapKeyDir(t *testing.T, put func(dir string)) {
	t.Helper()
	prev := ensureKeyDir
	t.Cleanup(func() { ensureKeyDir = prev })
	ensureKeyDir = func(parent *os.Root, name string, opts ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
		res, err := prev(parent, name, opts...)
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		dir := filepath.Join(parent.Name(), name)
		if rerr := os.Remove(dir); rerr != nil {
			t.Fatal(rerr)
		}
		put(dir)
		return res, nil
	}
}

// TestKeyRootJudgesTheDirectoryItOpens checks that the store judges the
// directory it opens, not the one it created: a directory another uid owns,
// put at the name between the create and the open, is refused. Only root can
// give the stand-in another owner.
func TestKeyRootJudgesTheDirectoryItOpens(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("only root can make a directory another uid owns")
	}
	swapKeyDir(t, func(dir string) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(dir, 568, 568); err != nil {
			t.Fatal(err)
		}
	})
	root, err := openKeyRoot(filepath.Join(t.TempDir(), "keys"), slog.New(slog.DiscardHandler))
	if root != nil {
		_ = root.Close()
	}
	if !errors.Is(err, filesafe.ErrNotOwned) {
		t.Errorf("openKeyRoot: %v, want ErrNotOwned for the directory it opened", err)
	}
}

// TestKeyRootLogsTheReachOfTheDirectoryItOpens checks that the one directory
// warning describes the directory the store opened: the created one is
// owner-only, and the one put at its name is group-readable.
func TestKeyRootLogsTheReachOfTheDirectoryItOpens(t *testing.T) {
	swapKeyDir(t, func(dir string) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	})
	dir := filepath.Join(t.TempDir(), "keys")
	logs := &lockedLogs{}
	root, err := openKeyRoot(dir, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatalf("openKeyRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	reach, err := filesafe.CheckDataDir(dir)
	if err != nil || reach == nil {
		t.Fatalf("fixture: CheckDataDir = %v, %v; want the opened directory reachable", reach, err)
	}
	want := `level=WARN msg="filesafe: private directory is not shown owner-only" reach="` + reach.String() + `"`
	if n := strings.Count(logs.String(), "private directory"); n != 1 || !strings.Contains(logs.String(), want) {
		t.Errorf("%d directory lines, want one: %s\n%s", n, want, logs)
	}
}

// errorTexts is the text of every error in err's tree.
func errorTexts(err error) []string {
	if err == nil {
		return nil
	}
	out := []string{err.Error()}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		out = append(out, errorTexts(u.Unwrap())...)
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			out = append(out, errorTexts(e)...)
		}
	}
	return out
}

// TestKeyFileDecodeErrorsQuoteNoFileText checks that a key file that does not
// decode is refused with the fixed errNotAPair and leaves none of its text in
// any error of the tree or any line: crypto/tls quotes a file's PEM labels,
// and a key file's content stays out of both.
func TestKeyFileDecodeErrorsQuoteNoFileText(t *testing.T) {
	const marker = "MARKERLABEL"
	planted := []byte("-----BEGIN " + marker + "-----\nAAAA\n-----END " + marker + "-----\n")
	quotes := func(err error, logs string) bool {
		return slices.ContainsFunc(errorTexts(err), func(s string) bool { return strings.Contains(s, marker) }) || strings.Contains(logs, marker)
	}
	for _, moved := range []bool{true, false} {
		t.Run(map[bool]string{true: "commit read-back, moved aside", false: "commit read-back, not moved"}[moved], func(t *testing.T) {
			d, dir, logs := testKeyDir(t)
			p, _ := encodedRoot(t)
			replayRename(t, dir, planted, syscall.EIO)
			if !moved {
				prev := renameAside
				t.Cleanup(func() { renameAside = prev })
				renameAside = func(*os.Root, string, string) error { return syscall.EBUSY }
			}
			err := d.commit(t.Context(), candidateFileName, p, nil)
			if !errors.Is(err, errNotAPair) || quotes(err, logs.String()) {
				t.Errorf("commit: %v, want errNotAPair underneath and no file text in the tree or a line:\n%s", err, logs)
			}
		})
	}
	t.Run("start", func(t *testing.T) {
		f := newCertsFixture(t)
		if err := os.Mkdir(f.keys, 0o700); err != nil {
			t.Fatal(err)
		}
		putFile(t, f.keys, rootFileName, planted, 0o600)
		_, err := f.open(t)
		refusal(t, err, RootFileUnreadable)
		if !errors.Is(err, errNotAPair) || quotes(err, f.logs.String()) {
			t.Errorf("OpenCerts: %v, want errNotAPair underneath and no file text in the tree or a line:\n%s", err, f.logs)
		}
	})
}
