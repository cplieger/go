package sealed

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// TestZeroKeyFile checks the zero KeyFile against its godoc ("The zero
// KeyFile has no path: its Sealer holds no key, its writes fail with
// filesafe.ErrEmptyPath, and its Close answers nil") and Go's rule that a
// zero value works or says it does not: each write answers ErrEmptyPath
// before and after Close, which answers nil twice, the Sealer answers
// ErrNoKey from every call, and nothing appears in the working directory,
// where a path of "" would land.
func TestZeroKeyFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	var f KeyFile
	writes := func(when string) {
		for name, write := range map[string]func(context.Context) error{"Create": f.Create, "rotate": f.rotate, "retire": f.retire} {
			if err := write(t.Context()); !errors.Is(err, filesafe.ErrEmptyPath) {
				t.Errorf("%s %s = %v, want filesafe.ErrEmptyPath", name, when, err)
			}
		}
	}
	writes("before Close")
	for _, name := range []string{"first Close", "second Close"} {
		if err := f.Close(); err != nil {
			t.Errorf("%s = %v, want nil", name, err)
		}
	}
	writes("after Close")
	checkNoKey(t, f.Sealer())
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		t.Errorf("the zero KeyFile made %s", e.Name())
	}
}

// TestNilKeyFileSealer checks the Sealer of a nil *KeyFile, what an app
// holds after OpenKeyFile failed, against the Sealer godoc ("a nil *Sealer
// hold[s] no key, so every call that needs one answers ErrNoKey"): it holds
// no key, while Seal and SealAtRest refuse an over-long payload
// (ErrTooLarge) and Seal a ttl under one second (ErrShortTTL) before they
// look for a key, so a caller's input error shows whatever the key state.
func TestNilKeyFileSealer(t *testing.T) {
	var f *KeyFile
	s := f.Sealer()
	checkNoKey(t, s)
	const purpose Purpose = "example/nil"
	if v, err := s.Seal(purpose, make([]byte, MaxPayload+1), time.Hour); v != "" || !errors.Is(err, ErrTooLarge) {
		t.Errorf("Seal(an over-long payload) = %q, %v; want ErrTooLarge", v, err)
	}
	if v, err := s.Seal(purpose, []byte("x"), time.Second-1); v != "" || !errors.Is(err, ErrShortTTL) {
		t.Errorf("Seal(a short ttl) = %q, %v; want ErrShortTTL", v, err)
	}
	if v, err := s.SealAtRest(purpose, make([]byte, MaxAtRestPayload+1)); v != "" || !errors.Is(err, ErrTooLarge) {
		t.Errorf("SealAtRest(an over-long payload) = %q, %v; want ErrTooLarge", v, err)
	}
}

// TestOpenKeyFilePath checks that OpenKeyFile refuses, before anything else
// on every system, a path filesafe.ValidatePath refuses (its godoc: empty
// is ErrEmptyPath; relative or holding a NUL is ErrUnsafePath), answering
// no KeyFile, and that OpenKeyFileReadOnly refuses it in the same words.
func TestOpenKeyFilePath(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		want       error
	}{
		{"empty", "", filesafe.ErrEmptyPath},
		{"relative", "sealing.key", filesafe.ErrUnsafePath},
		{"NUL", string(os.PathSeparator) + "sealing\x00.key", filesafe.ErrUnsafePath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := OpenKeyFile(t.Context(), tc.path)
			if f != nil || !errors.Is(err, tc.want) {
				t.Errorf("OpenKeyFile(%q) = a KeyFile %v, %v; want none, %v", tc.path, f != nil, err, tc.want)
			}
			o, roErr := OpenKeyFileReadOnly(t.Context(), tc.path)
			if o != nil || roErr == nil || err == nil || roErr.Error() != err.Error() {
				t.Errorf("OpenKeyFileReadOnly(%q) = an Opener %v, %v; want none, %v", tc.path, o != nil, roErr, err)
			}
		})
	}
}

// keyFileText returns the text of the vectors' key file named name.
func keyFileText(t *testing.T, name string) string {
	t.Helper()
	for _, kf := range loadVectors(t).KeyFiles {
		if kf.Name == name {
			return kf.Text
		}
	}
	t.Fatalf("the vectors hold no key file %q", name)
	return ""
}

// vectorIDs returns the vectors' key ids by key name.
func vectorIDs(t *testing.T) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for _, k := range loadVectors(t).Keys {
		ids[k.Name] = k.ID
	}
	return ids
}

// privateDir returns a new directory at 0700, the mode the key file's
// directory must have: t.TempDir's own is the umask's.
func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod the directory: %v", err)
	}
	return dir
}

// writeKeyFile writes text as dir/sealing.key at mode and returns its path.
func writeKeyFile(t *testing.T, dir, text string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, "sealing.key")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatalf("write the key file: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod the key file: %v", err)
	}
	return path
}

// openKeyFile opens path, failing the test on an error, and closes the
// KeyFile when the test ends.
func openKeyFile(t *testing.T, path string, opts ...KeyFileOption) *KeyFile {
	t.Helper()
	f, err := OpenKeyFile(t.Context(), path, opts...)
	if err != nil {
		t.Fatalf("OpenKeyFile: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// checkNoLease checks that no KeyFile holds the lease of the key file at
// path: filesafe's TryLease, which answers ErrLeaseHeld while another
// holder has it, takes it at once and gives it back.
func checkNoLease(t *testing.T, path string) {
	t.Helper()
	l, err := filesafe.TryLease(path + lockSuffix)
	if err != nil {
		t.Errorf("TryLease: %v; want the lease free", err)
		return
	}
	if err := l.Close(); err != nil {
		t.Errorf("give the lease back: %v", err)
	}
}

// checkKeyless checks that OpenKeyFile answered a KeyFile holding no key
// and no lease, and closes it when the test ends.
func checkKeyless(t *testing.T, f *KeyFile, err error) {
	t.Helper()
	if err != nil || f == nil {
		t.Fatalf("OpenKeyFile = a KeyFile %v, %v; want a keyless KeyFile, nil", f != nil, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if f.st.src.lease != nil {
		t.Error("a keyless KeyFile holds the lease")
	}
	checkNoKey(t, f.Sealer())
}

// openKeyless opens path, where nothing is, as a keyless KeyFile, and
// closes it when the test ends.
func openKeyless(t *testing.T, path string, opts ...KeyFileOption) *KeyFile {
	t.Helper()
	f, err := OpenKeyFile(t.Context(), path, opts...)
	checkKeyless(t, f, err)
	return f
}

// createKeyFile opens path, where nothing is, and creates its key file.
func createKeyFile(t *testing.T, path string, opts ...KeyFileOption) *KeyFile {
	t.Helper()
	f := openKeyless(t, path, opts...)
	if err := f.Create(t.Context()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	return f
}

// checkLeaseHeld checks that a KeyFile holds the lease of the key file at
// path where no key file is, so OpenKeyFile would not wait for it:
// filesafe's TryLease answers ErrLeaseHeld.
func checkLeaseHeld(t *testing.T, path string) {
	t.Helper()
	l, err := filesafe.TryLease(path + lockSuffix)
	if err == nil {
		_ = l.Close()
	}
	if !errors.Is(err, filesafe.ErrLeaseHeld) {
		t.Errorf("TryLease = %v; want ErrLeaseHeld while the lease is held", err)
	}
}

// checkInUse checks that another KeyFile holds the lease of the key file
// at path: an OpenKeyFile with a 100 ms context answers ErrKeyFileInUse.
func checkInUse(t *testing.T, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	f, err := OpenKeyFile(ctx, path)
	if f != nil {
		_ = f.Close()
	}
	if !errors.Is(err, ErrKeyFileInUse) {
		t.Errorf("a second OpenKeyFile = %v; want ErrKeyFileInUse while the lease is held", err)
	}
}

// keyLine is one key line of a key file.
type keyLine struct {
	word, id string
	key      [keyLen]byte
}

var keyLineRE = regexp.MustCompile(`^(current|previous) ([0-9a-f]{32}) ([0-9a-f]{64})$`)

// readKeyLines reads the key file at path with this test's own reading of
// docs/format.md's grammar: the version line, then key lines, each ending
// in LF, each id the RFC 5869 §2.3 transcription's id of its key.
func readKeyLines(t *testing.T, path string) []keyLine {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the key file: %v", err)
	}
	text, ok := strings.CutSuffix(string(data), "\n")
	lines := strings.Split(text, "\n")
	if !ok || lines[0] != "sealed-key/v1" {
		t.Fatalf("the key file %q is not version 1 text ending in LF", data)
	}
	var keys []keyLine
	for _, line := range lines[1:] {
		m := keyLineRE.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("the key file holds the line %q, not a key line", line)
		}
		k := keyLine{word: m[1], id: m[2], key: [keyLen]byte(fromHex(m[3]))}
		if want := hex.EncodeToString(refHKDF(k.key[:], nil, "sealed/key-id", idLen)); k.id != want {
			t.Errorf("the %s key's id = %s, want %s", k.word, k.id, want)
		}
		keys = append(keys, k)
	}
	return keys
}

// lineIDs returns the KeyIDs of a key file's lines.
func lineIDs(lines []keyLine) KeyIDs {
	var ids KeyIDs
	if len(lines) > 0 {
		ids.Current = lines[0].id
	}
	if len(lines) > 1 {
		ids.Previous = lines[1].id
	}
	return ids
}

func stubCheckDataDir(t *testing.T, fn func(dir string) (*filesafe.Reach, error)) {
	t.Helper()
	old := checkDataDir
	checkDataDir = fn
	t.Cleanup(func() { checkDataDir = old })
}

func stubOpenPrivateDirInRoot(t *testing.T, fn func(root *os.Root, name string) (*os.Root, *filesafe.Reach, error)) {
	t.Helper()
	old := openPrivateDirInRoot
	openPrivateDirInRoot = fn
	t.Cleanup(func() { openPrivateDirInRoot = old })
}

func stubAcquireLease(t *testing.T, fn func(ctx context.Context, lockPath string) (*filesafe.Lease, error)) {
	t.Helper()
	old := acquireLease
	acquireLease = fn
	t.Cleanup(func() { acquireLease = old })
}

func stubOpenPrivateDir(t *testing.T, fn func(dir string) (*os.Root, *filesafe.Reach, error)) {
	t.Helper()
	old := openPrivateDir
	openPrivateDir = fn
	t.Cleanup(func() { openPrivateDir = old })
}

func stubLeaseCovers(t *testing.T, fn func(l *filesafe.Lease) (bool, error)) {
	t.Helper()
	old := leaseCovers
	leaseCovers = fn
	t.Cleanup(func() { leaseCovers = old })
}

// stubWriteFile makes fn the write of every key file, called with the key
// directory's root and the name filesafe's root-relative writer is given.
func stubWriteFile(t *testing.T, fn func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error)) {
	t.Helper()
	old := writeFileInRoot
	writeFileInRoot = fn
	t.Cleanup(func() { writeFileInRoot = old })
}

// stubOpenRegularNoFollow makes fn the open of every key file, called with
// the key directory's root and the name.
func stubOpenRegularNoFollow(t *testing.T, fn func(root *os.Root, name string) (*os.File, os.FileInfo, error)) {
	t.Helper()
	old := openRegularInRoot
	openRegularInRoot = fn
	t.Cleanup(func() { openRegularInRoot = old })
}

// stubLstatPath makes fn OpenKeyFile's first Lstat of the key path.
func stubLstatPath(t *testing.T, fn func(path string) (fs.FileInfo, error)) {
	t.Helper()
	old := lstatPath
	lstatPath = fn
	t.Cleanup(func() { lstatPath = old })
}

// stubLstatInRoot makes fn the Lstat of the key path a write takes after
// it published.
func stubLstatInRoot(t *testing.T, fn func(root *os.Root, name string) (fs.FileInfo, error)) {
	t.Helper()
	old := lstatInRoot
	lstatInRoot = fn
	t.Cleanup(func() { lstatInRoot = old })
}

// openRefused is the open(2) error errno answers for path.
func openRefused(path string, errno syscall.Errno) error {
	return &fs.PathError{Op: "open", Path: path, Err: errno}
}

// notDurable makes the writeFile seam answer Durable false for a key file's
// write, after it reached the path, while the flag it returns is true.
func notDurable(t *testing.T) *bool {
	t.Helper()
	on := true
	stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		res, err := filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
		if on && err == nil {
			res.Durable = false
		}
		return res, err
	})
	return &on
}

func stubGeteuid(t *testing.T, euid int) {
	t.Helper()
	old := geteuid
	geteuid = func() int { return euid }
	t.Cleanup(func() { geteuid = old })
}

// checkRefusal checks that OpenKeyFile answered no KeyFile and an error
// matching each of is and none of isNot, as checkErr checks it.
func checkRefusal(t *testing.T, f *KeyFile, err error, name string, is, isNot []error) {
	t.Helper()
	if f != nil {
		_ = f.Close()
		t.Fatalf("OpenKeyFile = a KeyFile, %v; want none", err)
	}
	checkErr(t, err, name, is, isNot)
}

// ownNames are the names a caller passed for the fixture whose failure
// concerns path, which is its key file, its key directory, its lock file or
// a rotation file: the key file and its directory, as the caller gave them
// and as the directory's os.Root names them. Every test's key file ends in
// .key, and a test that passes the directory names its key file sealing.key.
func ownNames(path string) []string {
	key := path
	if i := strings.Index(key, rotationSuffix); i >= 0 {
		key = key[:i]
	}
	key = strings.TrimSuffix(key, lockSuffix)
	if !strings.HasSuffix(key, ".key") {
		key = filepath.Join(key, "sealing.key")
	}
	return []string{key, filepath.Dir(key), filepath.Base(key), "."}
}

// checkErr checks that err matches each of is and none of isNot, holds an
// *Error, reaches no derived path, and that its text holds neither path, the
// path of the file the failure concerns, nor a hex run a key line's id or key
// would leave.
func checkErr(t *testing.T, err error, path string, is, isNot []error) {
	t.Helper()
	if err == nil {
		t.Fatal("nil error")
	}
	for _, want := range is {
		if !errors.Is(err, want) {
			t.Errorf("%v does not match %v", err, want)
		}
	}
	for _, not := range isNot {
		if errors.Is(err, not) {
			t.Errorf("%v matches %v", err, not)
		}
	}
	if _, ok := errors.AsType[*Error](err); !ok {
		t.Errorf("%v holds no *Error", err)
	}
	checkOwnPaths(t, err, ownNames(path)...)
	if strings.Contains(err.Error(), path) {
		t.Errorf("%q names the path %s", err, path)
	}
	if strings.Contains(err.Error(), os.TempDir()) {
		t.Errorf("%q names a path under %s", err, os.TempDir())
	}
	if hexRun.MatchString(err.Error()) {
		t.Errorf("%q holds a hex run of 32 or more", err)
	}
}

// TestOpenKeyFile checks OpenKeyFile on the vectors' two-key file, which
// Python's cryptography computed (docs/format.md): its Sealer holds K2
// current and K1 previous, opens the vectors' values, sealed under K1, with
// current false (the Open and OpenAtRest godoc), and seals under K2. A path
// that cleans to the file opens it (filesafe.ValidatePath cleans a path
// before its check), and ENOTDIR on a path component (lstat(2)) is an
// error, never a missing key file.
func TestOpenKeyFile(t *testing.T) {
	v := loadVectors(t)
	ids := vectorIDs(t)
	dir := privateDir(t)
	path := writeKeyFile(t, dir, keyFileText(t, "two keys"), 0o600)
	t.Run("two keys", func(t *testing.T) {
		s := openKeyFile(t, path).Sealer()
		if got, want := s.KeyIDs(), (KeyIDs{Current: ids["K2"], Previous: ids["K1"]}); got != want {
			t.Errorf("KeyIDs = %+v, want %+v", got, want)
		}
		purpose := Purpose(v.Values.Purpose)
		if p, cur, err := s.Open(purpose, v.Values.Expiring); err != nil || cur || string(p) != v.Values.Payload {
			t.Errorf("Open(the vectors' value) = %q, %v, %v; want %q, false, nil", p, cur, err, v.Values.Payload)
		}
		if p, cur, err := s.OpenAtRest(purpose, v.Values.AtRest); err != nil || cur || string(p) != v.Values.Payload {
			t.Errorf("OpenAtRest(the vectors' value) = %q, %v, %v; want %q, false, nil", p, cur, err, v.Values.Payload)
		}
		value, err := s.SealAtRest("example/open", []byte("x"))
		if err != nil {
			t.Fatalf("SealAtRest: %v", err)
		}
		if _, cur, err := New(v.key(t, "K2")).OpenAtRest("example/open", value); err != nil || !cur {
			t.Errorf("New(K2).OpenAtRest = %v, %v; want the value open under K2", cur, err)
		}
	})
	t.Run("uncleaned path", func(t *testing.T) {
		f := openKeyFile(t, dir+"/absent/../sealing.key")
		if got := f.Sealer().KeyIDs().Current; got != ids["K2"] {
			t.Errorf("KeyIDs().Current = %q, want K2's", got)
		}
		if _, err := os.Lstat(path + lockSuffix); err != nil {
			t.Errorf("the lock file beside the cleaned path: %v", err)
		}
	})
	t.Run("a path component is a file", func(t *testing.T) {
		bothOpens(t, func(t *testing.T, open openFunc) {
			under := filepath.Join(path, "sealing.key")
			checkErr(t, open(t.Context(), under), under, []error{syscall.ENOTDIR}, []error{ErrUnsafeKeyFile, ErrKeyFileFormat})
		})
	})
}

// TestOpenKeyFileMissing checks that an open never creates a key file (the
// OpenKeyFile godoc): no directory, no OpenPrivateDir call, no lock file
// and no lease, also for a key file removed before its read in the
// directory OpenKeyFile checked; a done ctx does not fail it. A key
// directory removed, or its parent replaced by a file, after the first
// look is ErrKeyFileChanged matching the lookup's fs.ErrNotExist or
// ENOTDIR, and only a directory its check passes shows the file missing.
func TestOpenKeyFileMissing(t *testing.T) {
	text := keyFileText(t, "one key")
	var made int
	stubOpenPrivateDir(t, func(dir string) (*os.Root, *filesafe.Reach, error) {
		made++
		return filesafe.OpenPrivateDir(dir)
	})
	openCounted := func(t *testing.T, ctx context.Context, path string) (*KeyFile, error) {
		t.Helper()
		before := made
		f, err := OpenKeyFile(ctx, path)
		if made != before {
			t.Errorf("OpenKeyFile called OpenPrivateDir %d times", made-before)
		}
		return f, err
	}
	t.Run("no directory", func(t *testing.T) {
		dir := filepath.Join(privateDir(t), "keys")
		f, err := openCounted(t, t.Context(), filepath.Join(dir, "sealing.key"))
		checkKeyless(t, f, err)
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat(the directory) = %v; want none made", err)
		}
	})
	t.Run("no key file", func(t *testing.T) {
		dir := privateDir(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for _, c := range []context.Context{t.Context(), ctx} {
			f, err := openCounted(t, c, filepath.Join(dir, "sealing.key"))
			checkKeyless(t, f, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		for _, e := range entries {
			t.Errorf("OpenKeyFile made %s", e.Name())
		}
	})
	t.Run("key file gone by the read", func(t *testing.T) {
		path := writeKeyFile(t, privateDir(t), text, 0o600)
		// OpenKeyFile checks the directory again under the lease, when the
		// file is already gone.
		stubCheckDataDir(t, func(dir string) (*filesafe.Reach, error) {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("remove the key file: %v", err)
			}
			return filesafe.CheckDataDir(dir)
		})
		f, err := openCounted(t, t.Context(), path)
		checkKeyless(t, f, err)
		checkNoLease(t, path)
	})
	// A regular file in place of the key directory's parent leaves the
	// path naming no directory (path_resolution(7): ENOTDIR).
	removeDir := func(t *testing.T, dir string) {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove the directory: %v", err)
		}
	}
	fileForParent := func(t *testing.T, dir string) {
		parent := filepath.Dir(dir)
		if fi, err := os.Lstat(parent); err == nil && !fi.IsDir() {
			return
		}
		if err := os.Rename(parent, parent+".away"); err != nil {
			t.Errorf("move the parent: %v", err)
		}
		if err := os.WriteFile(parent, nil, 0o600); err != nil {
			t.Errorf("write a file in the parent's place: %v", err)
		}
	}
	for _, tc := range []struct {
		name        string
		gone        func(t *testing.T, dir string)
		is          error
		beforeCheck bool
	}{
		{"directory gone before its check", removeDir, fs.ErrNotExist, true},
		{"directory gone after its check", removeDir, fs.ErrNotExist, false},
		{"a file in its parent's place before its check", fileForParent, syscall.ENOTDIR, true},
		{"a file in its parent's place after its check", fileForParent, syscall.ENOTDIR, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bothOpens(t, func(t *testing.T, open openFunc) {
				dir := filepath.Join(privateDir(t), "parent", "keys")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				path := writeKeyFile(t, dir, text, 0o600)
				stubCheckDataDir(t, func(d string) (*filesafe.Reach, error) {
					if tc.beforeCheck {
						tc.gone(t, dir)
						return filesafe.CheckDataDir(d)
					}
					reach, err := filesafe.CheckDataDir(d)
					tc.gone(t, dir)
					return reach, err
				})
				before := made
				checkErr(t, open(t.Context(), path), dir, []error{ErrKeyFileChanged, tc.is}, []error{ErrUnsafeKeyFile})
				if made != before {
					t.Errorf("the open called OpenPrivateDir %d times", made-before)
				}
				if _, err := os.Lstat(dir); !errors.Is(err, tc.is) {
					t.Errorf("Lstat(the directory) = %v; want it not made again", err)
				}
			})
		})
	}
	// A directory check that fails once the key file went shows no
	// directory, so no absence: its error, with no KeyFile.
	t.Run("directory unchecked once the key file went", func(t *testing.T) {
		bothOpens(t, func(t *testing.T, open openFunc) {
			dir := filepath.Join(privateDir(t), "keys")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := writeKeyFile(t, dir, text, 0o600)
			checks := 0
			stubCheckDataDir(t, func(d string) (*filesafe.Reach, error) {
				checks++
				if checks == 1 {
					if err := os.RemoveAll(dir); err != nil {
						t.Errorf("remove the directory: %v", err)
					}
					return filesafe.CheckDataDir(d)
				}
				return nil, &fs.PathError{Op: "open", Path: d, Err: syscall.EIO}
			})
			checkErr(t, open(t.Context(), path), dir, []error{syscall.EIO}, []error{ErrKeyFileChanged, ErrUnsafeKeyFile, fs.ErrNotExist})
		})
	})
}

// TestUnsafeKeyFile checks each refusal of a key file another user could
// replace or that is not a key file's kind of object (the ErrUnsafeKeyFile
// godoc), from the open descriptor's fstat (inode(7): the owner),
// filesafe.OpenRegularInRootNoFollow (a final symlink, anything not a
// regular file, a FIFO without blocking: open(2) O_NOFOLLOW, O_NONBLOCK) and
// filesafe.CheckDataDir (a symlink). Each holds the refused file's path,
// and the lease taken for the read is given back; a 0400 file opens. No
// mode is refused: TestReachableModesOpen.
func TestUnsafeKeyFile(t *testing.T) {
	text := keyFileText(t, "one key")
	for _, tc := range []struct {
		name string
		make func(t *testing.T, dir string) string
		is   error
		says string
		dir  bool // the key directory is refused, not the key file
	}{
		{"symlink", func(t *testing.T, dir string) string {
			real := writeKeyFile(t, dir, text, 0o600)
			link := filepath.Join(dir, "link.key")
			if err := os.Symlink(real, link); err != nil {
				t.Fatal(err)
			}
			return link
		}, filesafe.ErrSymlinkTarget, "", false},
		{"FIFO", func(t *testing.T, dir string) string {
			path := filepath.Join(dir, "sealing.key")
			if err := mkfifo(path); err != nil {
				t.Fatal(err)
			}
			return path
		}, filesafe.ErrNotRegular, "", false},
		{"directory a symlink", func(t *testing.T, dir string) string {
			keys := filepath.Join(dir, "keys")
			if err := os.Mkdir(keys, 0o700); err != nil {
				t.Fatal(err)
			}
			writeKeyFile(t, keys, text, 0o600)
			link := filepath.Join(dir, "link")
			if err := os.Symlink(keys, link); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(link, "sealing.key")
		}, filesafe.ErrSymlinkTarget, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bothOpens(t, func(t *testing.T, open openFunc) {
				path := tc.make(t, privateDir(t))
				refused := path
				if tc.dir {
					refused = filepath.Dir(path)
				}
				err := open(t.Context(), path)
				checkErr(t, err, refused, []error{ErrUnsafeKeyFile, tc.is}, []error{ErrKeyFileFormat})
				if err != nil && !strings.Contains(err.Error(), tc.says) {
					t.Errorf("%q does not say %q", err, tc.says)
				}
				checkNoLease(t, path)
			})
		})
	}
	t.Run("another owner", func(t *testing.T) {
		bothOpens(t, func(t *testing.T, open openFunc) {
			path := writeKeyFile(t, privateDir(t), text, 0o600)
			stubGeteuid(t, os.Geteuid()+1)
			err := open(t.Context(), path)
			checkErr(t, err, path, []error{ErrUnsafeKeyFile}, nil)
			if want := fmt.Sprintf("owned by uid %d", uint32(os.Geteuid())); err != nil && !strings.Contains(err.Error(), want) {
				t.Errorf("%q does not say %q", err, want)
			}
			checkNoLease(t, path)
		})
	})
	// The unprivileged witness of TestForeignKeyFile's real file: the file
	// is this user's and the euid seen another, and the open is refused
	// (open(2) EACCES), as for another user's 0600 file. Create on a keyless
	// KeyFile finds that file at the path: ErrKeyExists, writing nothing.
	t.Run("another owner, unreadable", func(t *testing.T) {
		bothOpens(t, func(t *testing.T, open openFunc) {
			dir := privateDir(t)
			g := openKeyless(t, filepath.Join(dir, "sealing.key"))
			path := writeKeyFile(t, dir, text, 0o600)
			stubGeteuid(t, os.Geteuid()+1)
			stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
				return nil, nil, openRefused(name, syscall.EACCES)
			})
			refused := []error{ErrUnsafeKeyFile, fs.ErrPermission}
			owned := fmt.Sprintf("owned by uid %d", uint32(os.Geteuid()))
			err := open(t.Context(), path)
			checkErr(t, err, path, refused, []error{ErrKeyFileFormat})
			if err != nil && !strings.Contains(err.Error(), owned) {
				t.Errorf("%q does not say %q", err, owned)
			}
			checkNoLease(t, path)
			before := statePath(t, path)
			checkErr(t, g.Create(t.Context()), path, []error{ErrKeyExists, ErrUnsafeKeyFile, fs.ErrPermission}, nil)
			checkUnchanged(t, path, before)
			checkNoLease(t, path)
		})
	})
	// A file this user owns and cannot open is not another user's: the
	// refusal stays the open's, as when the file goes before it is looked at.
	for _, tc := range []struct {
		name string
		gone bool
	}{{"own file, unreadable", false}, {"unreadable, then gone", true}} {
		t.Run(tc.name, func(t *testing.T) {
			bothOpens(t, func(t *testing.T, open openFunc) {
				path := writeKeyFile(t, privateDir(t), text, 0o600)
				if tc.gone {
					stubGeteuid(t, os.Geteuid()+1)
				}
				stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
					if tc.gone {
						if err := root.Remove(name); err != nil {
							t.Errorf("remove the key file: %v", err)
						}
					}
					return nil, nil, openRefused(name, syscall.EACCES)
				})
				err := open(t.Context(), path)
				checkErr(t, err, path, []error{fs.ErrPermission}, []error{ErrUnsafeKeyFile})
				checkNoLease(t, path)
			})
		})
	}
	// A file this user owns at a mode that refuses its owner the open
	// (open(2) EACCES; root opens it, so the open is refused for root too)
	// answers the open's own refusal: its mode is never refused.
	t.Run("own file at mode 0044, unreadable", func(t *testing.T) {
		bothOpens(t, func(t *testing.T, open openFunc) {
			path := writeKeyFile(t, privateDir(t), text, 0o044)
			stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
				f, fi, err := filesafe.OpenRegularInRootNoFollow(root, name)
				if err != nil {
					return f, fi, err
				}
				_ = f.Close()
				return nil, nil, openRefused(name, syscall.EACCES)
			})
			checkErr(t, open(t.Context(), path), path, []error{fs.ErrPermission}, []error{ErrUnsafeKeyFile, ErrKeyFileFormat})
			checkNoLease(t, path)
		})
	})
	t.Run("mode 0400", func(t *testing.T) {
		f := openKeyFile(t, writeKeyFile(t, privateDir(t), text, 0o400))
		if got := f.Sealer().KeyIDs().Current; got != vectorIDs(t)["K1"] {
			t.Errorf("KeyIDs().Current = %q, want K1's", got)
		}
	})
}

// TestLstatRefused checks a key file whose first Lstat is refused
// (lstat(2) EACCES: a directory on the path cannot be searched) in a key
// directory another user took, which filesafe's CheckDataDir refuses: the
// answer is the directory's refusal, ErrUnsafeKeyFile with
// filesafe.ErrNotOwned, and still matches fs.ErrPermission, the cause the
// Lstat gave, with no key and no lease.
func TestLstatRefused(t *testing.T) {
	bothOpens(t, func(t *testing.T, open openFunc) {
		path := writeKeyFile(t, privateDir(t), keyFileText(t, "one key"), 0o600)
		dir := filepath.Dir(path)
		stubLstatPath(t, func(p string) (fs.FileInfo, error) {
			if p == path {
				return nil, &fs.PathError{Op: "lstat", Path: p, Err: syscall.EACCES}
			}
			return os.Lstat(p)
		})
		stubCheckDataDir(t, func(d string) (*filesafe.Reach, error) {
			if d == dir {
				return nil, fmt.Errorf("%w: %s", filesafe.ErrNotOwned, d)
			}
			return filesafe.CheckDataDir(d)
		})
		err := open(t.Context(), path)
		checkErr(t, err, dir, []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned, fs.ErrPermission}, nil)
		checkNoLease(t, path)
	})
}

// TestSymlinkedAncestor pins docs/key-file.md "Where to put it": only the
// key directory itself must not be a symlink. A symlink above it resolves,
// since O_NOFOLLOW refuses a symlink only in the final component (open(2)),
// so Create, rotate and a reopen all reach the directory it points into.
func TestSymlinkedAncestor(t *testing.T) {
	dir := privateDir(t)
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(link, "keys", "sealing.key")
	f := createKeyFile(t, path)
	if err := f.rotate(t.Context()); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	ids := f.Sealer().KeyIDs()
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := lineIDs(readKeyLines(t, filepath.Join(target, "keys", "sealing.key"))); got != ids {
		t.Errorf("the file in the target directory holds %+v, want %+v", got, ids)
	}
	if got := openKeyFile(t, path).Sealer().KeyIDs(); got != ids {
		t.Errorf("reopened KeyIDs = %+v, want %+v", got, ids)
	}
}

// statInfo is a FileInfo whose Sys is st, the fstat(2) answer ownerErr
// reads.
type statInfo struct {
	fs.FileInfo
	st *syscall.Stat_t
}

func (i statInfo) Sys() any { return i.st }

// TestOwnerUIDs checks that the owner check compares and names uids as
// uid_t, an unsigned 32-bit value (stat(2) st_uid, inode(7)), for uids of
// 2^31 and over. The geteuid seam answers what os.Geteuid's int holds for
// them on a 32-bit build, where they arrive negative, so the check holds on
// every GOARCH.
func TestOwnerUIDs(t *testing.T) {
	const wrapped2p31, wrappedMax = -1 << 31, -2 // uids 2147483648 and 4294967294
	for _, tc := range []struct {
		name string
		uid  uint32
		euid int
		says string
	}{
		{"same uid 2147483648", 1 << 31, wrapped2p31, ""},
		{"owner 4294967294", 4294967294, wrapped2p31, "owned by uid 4294967294, not the effective uid 2147483648"},
		{"effective uid 4294967294", 1 << 31, wrappedMax, "owned by uid 2147483648, not the effective uid 4294967294"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubGeteuid(t, tc.euid)
			err := ownerErr(keyFileAt("sealing.key"), statInfo{st: &syscall.Stat_t{Uid: tc.uid, Mode: 0o600}}, nil)
			switch {
			case tc.says == "" && err != nil:
				t.Errorf("ownerErr = %v, want nil for the effective uid's file", err)
			case tc.says != "" && (!errors.Is(err, ErrUnsafeKeyFile) || !strings.Contains(fmt.Sprint(err), tc.says)):
				t.Errorf("ownerErr = %v, want ErrUnsafeKeyFile saying %q", err, tc.says)
			}
		})
	}
}

// TestKeyFileReadBound checks the ErrKeyFileFormat godoc's "or over 512
// bytes" at its edge: a 512-byte file reaches the parser, which refuses its
// first line, and a 513-byte one is refused by filesafe.ReadBoundedFile's
// ErrFileTooLarge ("if the file exceeds maxBytes") before any parse. Both
// name the key file, and the lease taken for the read is given back.
func TestKeyFileReadBound(t *testing.T) {
	for _, tc := range []struct {
		name    string
		size    int
		is, not error
	}{
		{"512 bytes", 512, ErrKeyFileFormat, filesafe.ErrFileTooLarge},
		{"513 bytes", 513, filesafe.ErrFileTooLarge, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bothOpens(t, func(t *testing.T, open openFunc) {
				path := writeKeyFile(t, privateDir(t), strings.Repeat("x", tc.size-1)+"\n", 0o600)
				not := []error{ErrUnsafeKeyFile}
				if tc.not != nil {
					not = append(not, tc.not)
				}
				err := open(t.Context(), path)
				checkErr(t, err, path, []error{ErrKeyFileFormat, tc.is}, not)
				checkNoLease(t, path)
			})
		})
	}
}

// resizeAfterOpen makes the open of the key file at path, once, truncate
// the file to size after the open, so the descriptor's fstat from the open
// reports another size than a read then finds (truncate(2): a file made
// longer reads as null bytes; read(2): 0 at end of file).
func resizeAfterOpen(t *testing.T, path string, size int) {
	t.Helper()
	once := true
	stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
		f, fi, err := filesafe.OpenRegularInRootNoFollow(root, name)
		if err == nil && once && name == filepath.Base(path) {
			once = false
			if terr := os.Truncate(filepath.Join(root.Name(), name), int64(size)); terr != nil {
				t.Errorf("truncate the key file: %v", terr)
			}
		}
		return f, fi, err
	})
}

// TestKeyFileShrunk checks a key file that shrinks between its open and its
// read, which the read cannot tell from a file cut short: fewer bytes than
// the open descriptor's fstat reported are io.ErrUnexpectedEOF (the io
// package docs: EOF in the middle of a fixed-size block), never a ring of
// the bytes read nor ErrKeyFileFormat, at a line boundary, where the bytes
// read are a one-key file, or within a line. The lease taken for the read
// is given back.
func TestKeyFileShrunk(t *testing.T) {
	two := keyFileText(t, "two keys")
	cut := len(strings.SplitAfter(two, "\n")[0]) + len(strings.SplitAfter(two, "\n")[1])
	for _, tc := range []struct {
		name string
		size int
	}{{"at a line boundary", cut}, {"within a line", cut - 20}} {
		t.Run(tc.name, func(t *testing.T) {
			bothOpens(t, func(t *testing.T, open openFunc) {
				path := writeKeyFile(t, privateDir(t), two, 0o600)
				resizeAfterOpen(t, path, tc.size)
				err := open(t.Context(), path)
				checkErr(t, err, path, []error{io.ErrUnexpectedEOF}, []error{ErrKeyFileFormat, ErrUnsafeKeyFile})
				checkNoLease(t, path)
			})
		})
	}
	// A file grown after the open reads more bytes than its fstat reported:
	// what was read is no file a single write left, so it is no ring.
	t.Run("grown", func(t *testing.T) {
		bothOpens(t, func(t *testing.T, open openFunc) {
			path := writeKeyFile(t, privateDir(t), two, 0o600)
			resizeAfterOpen(t, path, len(two)+20)
			err := open(t.Context(), path)
			checkErr(t, err, path, nil, []error{io.ErrUnexpectedEOF, ErrKeyFileFormat, ErrUnsafeKeyFile})
			if err != nil && !strings.Contains(err.Error(), "changed during the read") {
				t.Errorf("%q does not say %q", err, "changed during the read")
			}
			checkNoLease(t, path)
		})
	})
}

// TestLease checks that a KeyFile holding a key holds its lease from
// OpenKeyFile to Close (the KeyFile and Close godoc; flock(2): a lock
// belongs to an open file description): a second OpenKeyFile here answers
// ErrKeyFileInUse, filesafe.ErrLeaseHeld and ctx's error at its deadline,
// or takes the lease within one 50 ms poll of Close; once closed, the
// Sealer holds no key, the writes answer fs.ErrClosed, a second Close nil,
// and the lock file stays. A done ctx is its error, not ErrKeyFileInUse.
func TestLease(t *testing.T) {
	path := writeKeyFile(t, privateDir(t), keyFileText(t, "one key"), 0o600)
	lockPath := path + lockSuffix
	t.Run("held", func(t *testing.T) {
		openKeyFile(t, path)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		f, err := OpenKeyFile(ctx, path)
		checkRefusal(t, f, err, lockPath, []error{ErrKeyFileInUse, filesafe.ErrLeaseHeld, context.DeadlineExceeded}, []error{ErrUnsafeKeyFile})
	})
	t.Run("released at Close", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			a, err := OpenKeyFile(t.Context(), path)
			if err != nil {
				t.Fatalf("OpenKeyFile: %v", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			type opened struct {
				f   *KeyFile
				err error
			}
			done := make(chan opened, 1)
			go func() {
				f, err := OpenKeyFile(ctx, path)
				done <- opened{f, err}
			}()
			time.Sleep(time.Second)
			select {
			case r := <-done:
				t.Fatalf("a second OpenKeyFile returned while the first held the lease: %v", r.err)
			default:
			}
			closed := time.Now()
			if err := a.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			select {
			case r := <-done:
				if r.err != nil {
					t.Fatalf("the waiting OpenKeyFile: %v", r.err)
				}
				if waited := time.Since(closed); waited > 50*time.Millisecond {
					t.Errorf("the waiting OpenKeyFile took the lease %v after Close, over one 50 ms poll", waited)
				}
				if got := r.f.Sealer().KeyIDs().Current; got != vectorIDs(t)["K1"] {
					t.Errorf("the second KeyFile's KeyIDs().Current = %q, want K1's", got)
				}
				if err := r.f.Close(); err != nil {
					t.Errorf("Close the second KeyFile: %v", err)
				}
			case <-time.After(time.Second):
				t.Error("a second OpenKeyFile still waits 1s after Close")
				cancel()
				<-done
			}
			checkNoKey(t, a.Sealer())
			checkClosedWrites(t, a)
			if err := a.Close(); err != nil {
				t.Errorf("second Close = %v, want nil", err)
			}
		})
		if _, err := os.Lstat(lockPath); err != nil {
			t.Errorf("the lock file after Close: %v; want it kept", err)
		}
	})
	t.Run("done context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		f, err := OpenKeyFile(ctx, path)
		checkRefusal(t, f, err, lockPath, []error{context.Canceled}, []error{ErrKeyFileInUse, ErrUnsafeKeyFile})
	})
}

// checkClosedWrites checks that each of f's writes answers fs.ErrClosed, as
// the Close godoc says of a closed KeyFile, and Create makes no directory.
func checkClosedWrites(t *testing.T, f *KeyFile) {
	t.Helper()
	stubOpenPrivateDir(t, func(dir string) (*os.Root, *filesafe.Reach, error) {
		t.Errorf("a closed KeyFile's Create called OpenPrivateDir(%s)", dir)
		return nil, nil, nil
	})
	for name, write := range map[string]func(context.Context) error{"Create": f.Create, "rotate": f.rotate, "retire": f.retire} {
		if err := write(t.Context()); !errors.Is(err, fs.ErrClosed) {
			t.Errorf("%s after Close = %v, want fs.ErrClosed", name, err)
		}
	}
}

// TestLockFileRefused checks that each unsafe thing at <path>.lock an
// unprivileged test can make is, from OpenKeyFile and a keyless Create,
// ErrUnsafeKeyFile wrapping filesafe's AcquireLease refusal (its godoc: "a
// symlink (ErrSymlinkTarget), ErrNotRegular and ErrNotOwned refuse"),
// naming the lock file, before the key file is read (it is no key file) or
// written. A FIFO does not block the open (open(2) O_NONBLOCK).
func TestLockFileRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(t *testing.T, lockPath string)
		is   error
	}{
		{"symlink", func(t *testing.T, lockPath string) {
			target := lockPath + ".target"
			if err := os.WriteFile(target, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, lockPath); err != nil {
				t.Fatal(err)
			}
		}, filesafe.ErrSymlinkTarget},
		{"directory", func(t *testing.T, lockPath string) {
			if err := os.Mkdir(lockPath, 0o700); err != nil {
				t.Fatal(err)
			}
		}, filesafe.ErrNotRegular},
		{"unix socket", func(t *testing.T, lockPath string) {
			// A socket path holds at most 107 bytes (unix(7) sun_path), which
			// a temporary directory's can pass: bind it from its directory.
			t.Chdir(filepath.Dir(lockPath))
			l, err := net.Listen("unix", filepath.Base(lockPath))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = l.Close() })
		}, filesafe.ErrNotRegular},
		{"FIFO", func(t *testing.T, lockPath string) {
			if err := mkfifo(lockPath); err != nil {
				t.Fatal(err)
			}
		}, filesafe.ErrNotRegular},
	} {
		t.Run("open "+tc.name, func(t *testing.T) {
			bothOpens(t, func(t *testing.T, open openFunc) {
				path := writeKeyFile(t, privateDir(t), "not a key file\n", 0o600)
				lockPath := path + lockSuffix
				tc.make(t, lockPath)
				err := open(t.Context(), path)
				checkErr(t, err, lockPath, []error{ErrUnsafeKeyFile, tc.is}, []error{ErrKeyFileFormat, ErrKeyFileInUse})
			})
		})
		t.Run("Create "+tc.name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			lockPath := path + lockSuffix
			f := openKeyless(t, path)
			tc.make(t, lockPath)
			checkErr(t, f.Create(t.Context()), lockPath, []error{ErrUnsafeKeyFile, tc.is}, []error{ErrKeyExists, ErrKeyFileInUse})
			checkNoWrite(t, f, path)
		})
	}
}

// TestWideLockFileIsLeased checks that a lock file open to group or other
// refuses neither a keyless Create, which holds the lease on it, nor either
// open, as filesafe's AcquireLease leases it, and is still the same file at
// the mode it was found with.
func TestWideLockFileIsLeased(t *testing.T) {
	for _, mode := range []os.FileMode{0o644, 0o640} {
		t.Run(fmt.Sprintf("%#o", mode), func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			lockPath := path + lockSuffix
			f := openKeyless(t, path)
			wideLockFile(mode)(t, lockPath)
			made, err := os.Lstat(lockPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Create(t.Context()); err != nil {
				t.Fatalf("Create beside a %#o lock file = %v, want nil", mode, err)
			}
			checkLeaseHeld(t, path)
			if err := f.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			bothOpens(t, func(t *testing.T, open openFunc) {
				if err := open(t.Context(), path); err != nil {
					t.Errorf("open beside a %#o lock file = %v, want nil", mode, err)
				}
			})
			fi, err := os.Lstat(lockPath)
			if err != nil {
				t.Fatalf("Lstat(the lock file): %v", err)
			}
			if !os.SameFile(made, fi) || fi.Mode().Perm() != mode {
				t.Errorf("the lock file is %v at %#o, want the one made at %#o, kept", fi.Name(), fi.Mode().Perm(), mode)
			}
		})
	}
}

// checkNoWrite checks that a keyless KeyFile's refused Create wrote no key
// file and holds no key and no lease.
func checkNoWrite(t *testing.T, f *KeyFile, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat(the key file) = %v; want none written", err)
	}
	if f.st.src.lease != nil {
		t.Error("the KeyFile holds the lease")
	}
	checkNoKey(t, f.Sealer())
}

// wideLockFile makes an empty lock file at mode.
func wideLockFile(mode os.FileMode) func(t *testing.T, lockPath string) {
	return func(t *testing.T, lockPath string) {
		if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(lockPath, mode); err != nil {
			t.Fatal(err)
		}
	}
}

// leaseCtxKey marks the context a test passes OpenKeyFile, so the
// acquireLease seam can see it was handed the caller's.
type leaseCtxKey struct{}

// TestLeaseAnswers checks, through the acquireLease seam, how OpenKeyFile
// and a keyless Create answer each error filesafe's AcquireLease and
// ErrLeaseHeld godoc name: ErrLeaseHeld is ErrKeyFileInUse; each refusal
// ErrUnsafeKeyFile; a bare context error, ENOLCK, ErrRaced and
// fs.ErrNotExist are themselves, the last a missing key file to
// OpenKeyFile once the key file is gone too; a wait Close ended is
// fs.ErrClosed (context.Cause). Each call gets a context of the caller's
// and path+".lock", and each error names the file.
func TestLeaseAnswers(t *testing.T) {
	text := keyFileText(t, "one key")
	cases := []struct {
		name   string
		answer func(lockPath string) error
		is     []error
		isNot  []error
	}{
		{"lease held", func(p string) error {
			return fmt.Errorf("%w: %s: %w", filesafe.ErrLeaseHeld, p, context.DeadlineExceeded)
		}, []error{ErrKeyFileInUse, filesafe.ErrLeaseHeld, context.DeadlineExceeded}, []error{ErrUnsafeKeyFile}},
		{"bare context error", func(string) error {
			return context.DeadlineExceeded
		}, []error{context.DeadlineExceeded}, []error{ErrKeyFileInUse, ErrUnsafeKeyFile}},
		{"symlink", func(p string) error {
			return fmt.Errorf("%w: %s: %w", filesafe.ErrSymlinkTarget, p, syscall.ELOOP)
		}, []error{ErrUnsafeKeyFile, filesafe.ErrSymlinkTarget}, []error{ErrKeyFileInUse}},
		{"not regular", func(string) error {
			return fmt.Errorf("%w (type %s)", filesafe.ErrNotRegular, fs.ModeDir)
		}, []error{ErrUnsafeKeyFile, filesafe.ErrNotRegular}, []error{ErrKeyFileInUse}},
		{"not owned", func(p string) error {
			return fmt.Errorf("%w: %s: owned by uid 0, want the effective uid 1000", filesafe.ErrNotOwned, p)
		}, []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned}, []error{ErrKeyFileInUse}},
		{"not owned, and held by its owner", func(p string) error {
			return fmt.Errorf("%w: %s: %w", filesafe.ErrLeaseHeld, p, filesafe.ErrNotOwned)
		}, []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned, filesafe.ErrLeaseHeld}, []error{ErrKeyFileInUse}},
		{"flock ENOLCK", func(p string) error {
			return &fs.PathError{Op: "flock", Path: p, Err: syscall.ENOLCK}
		}, []error{syscall.ENOLCK}, []error{ErrUnsafeKeyFile, ErrKeyFileInUse}},
		{"lock path missing", func(p string) error {
			return &fs.PathError{Op: "open", Path: p, Err: syscall.ENOENT}
		}, []error{fs.ErrNotExist}, []error{ErrUnsafeKeyFile, ErrKeyFileInUse}},
		{"lock file replaced until ctx ended", func(p string) error {
			return fmt.Errorf("%w: %w", fmt.Errorf("%w: %s", filesafe.ErrRaced, p), context.DeadlineExceeded)
		}, []error{filesafe.ErrRaced, context.DeadlineExceeded}, []error{ErrKeyFileInUse, ErrUnsafeKeyFile}},
	}
	stub := func(t *testing.T, lockPath string, answer func(string) error) {
		stubAcquireLease(t, func(ctx context.Context, got string) (*filesafe.Lease, error) {
			if got != lockPath {
				t.Errorf("acquireLease(%q), want %q", got, lockPath)
			}
			if ctx.Value(leaseCtxKey{}) == nil {
				t.Error("acquireLease was not handed a context of the caller's")
			}
			return nil, answer(got)
		})
	}
	callerCtx := func(t *testing.T) context.Context { return context.WithValue(t.Context(), leaseCtxKey{}, true) }
	for _, tc := range cases {
		t.Run("OpenKeyFile "+tc.name, func(t *testing.T) {
			path := writeKeyFile(t, privateDir(t), text, 0o600)
			stub(t, path+lockSuffix, tc.answer)
			f, err := OpenKeyFile(callerCtx(t), path)
			checkRefusal(t, f, err, path+lockSuffix, tc.is, tc.isNot)
		})
		t.Run("Create "+tc.name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := openKeyless(t, path)
			stub(t, path+lockSuffix, tc.answer)
			checkErr(t, f.Create(callerCtx(t)), path+lockSuffix, tc.is, append([]error{fs.ErrClosed}, tc.isNot...))
			checkNoWrite(t, f, path)
		})
	}
	// The lock file's open refused (open(2) EACCES) in a key directory
	// another user took during the wait is that directory's refusal, as for
	// the lease check, keeping the open's errno.
	for _, name := range []string{"OpenKeyFile", "Create"} {
		t.Run(name+" lease refused in another user's directory", func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "keys")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "sealing.key")
			var g *KeyFile
			if name == "OpenKeyFile" {
				writeKeyFile(t, dir, text, 0o600)
			} else {
				g = openKeyless(t, path)
			}
			taken := false
			stubAcquireLease(t, func(_ context.Context, lockPath string) (*filesafe.Lease, error) {
				taken = true
				return nil, &fs.PathError{Op: "open", Path: lockPath, Err: syscall.EACCES}
			})
			stubCheckDataDir(t, func(d string) (*filesafe.Reach, error) {
				if taken && d == dir {
					return nil, fmt.Errorf("%w: ownership could not be determined: %w", filesafe.ErrNotOwned,
						&fs.PathError{Op: "open", Path: d, Err: syscall.EACCES})
				}
				return filesafe.CheckDataDir(d)
			})
			refused := []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned, fs.ErrPermission}
			if g == nil {
				f, err := OpenKeyFile(t.Context(), path)
				checkRefusal(t, f, err, dir, refused, []error{ErrKeyFileInUse})
				return
			}
			checkErr(t, g.Create(t.Context()), dir, refused, []error{ErrKeyFileInUse, ErrKeyExists})
			checkNoWrite(t, g, path)
		})
	}
	t.Run("OpenKeyFile lock path missing, key file gone", func(t *testing.T) {
		path := writeKeyFile(t, privateDir(t), text, 0o600)
		stubAcquireLease(t, func(_ context.Context, lockPath string) (*filesafe.Lease, error) {
			if err := os.Remove(path); err != nil {
				t.Errorf("remove the key file: %v", err)
			}
			return nil, &fs.PathError{Op: "open", Path: lockPath, Err: syscall.ENOENT}
		})
		f, err := OpenKeyFile(t.Context(), path)
		checkKeyless(t, f, err)
	})
	closeEnded := []struct {
		name   string
		answer func(ctx context.Context, lockPath string) error
	}{
		{"bare context error", func(ctx context.Context, _ string) error { return ctx.Err() }},
		{"lease held", func(ctx context.Context, p string) error {
			return fmt.Errorf("%w: %s: %w", filesafe.ErrLeaseHeld, p, ctx.Err())
		}},
		{"not regular", func(context.Context, string) error {
			return fmt.Errorf("%w (type %s)", filesafe.ErrNotRegular, fs.ModeDir)
		}},
		{"lock file replaced", func(ctx context.Context, p string) error {
			return fmt.Errorf("%w: %w", fmt.Errorf("%w: %s", filesafe.ErrRaced, p), ctx.Err())
		}},
	}
	for _, tc := range closeEnded {
		t.Run("Create, Close ends the wait, "+tc.name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := openKeyless(t, path)
			closed := make(chan error, 1)
			stubAcquireLease(t, func(ctx context.Context, lockPath string) (*filesafe.Lease, error) {
				go func() { closed <- f.Close() }()
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
					t.Error("Close did not end the lease wait")
				}
				return nil, tc.answer(ctx, lockPath)
			})
			checkErr(t, f.Create(t.Context()), path, []error{fs.ErrClosed}, []error{ErrKeyFileInUse, ErrUnsafeKeyFile})
			if err := <-closed; err != nil {
				t.Errorf("Close = %v, want nil", err)
			}
			checkNoWrite(t, f, path)
		})
	}
	t.Run("Create, its own deadline ends the wait", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		stubAcquireLease(t, func(ctx context.Context, lockPath string) (*filesafe.Lease, error) {
			<-ctx.Done()
			return nil, fmt.Errorf("%w: %s: %w", filesafe.ErrLeaseHeld, lockPath, ctx.Err())
		})
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		checkErr(t, f.Create(ctx), path+lockSuffix, []error{ErrKeyFileInUse, context.DeadlineExceeded}, []error{fs.ErrClosed})
		checkNoWrite(t, f, path)
	})
}
