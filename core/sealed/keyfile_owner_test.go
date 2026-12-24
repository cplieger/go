package sealed

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/core/filesafe"
)

// Root passes every permission check, so a root suite runs each test here
// again in a copy of the test binary as nobody, with nobodyChild set, in
// the tree it built as the working directory (runAsNobody). Linux only.
const (
	nobodyUID   = 65534
	nobodyChild = "SEALED_TEST_NOBODY_CHILD"
	nobodyReady = "sealed-test: waiting for the parent"
)

// TestForeignKeyDir checks the refusal of a key directory another user
// owns at 0700, which this user cannot enter (the filesafe.ErrNotOwned
// contract: a directory whose owner's mode refused the open is ErrNotOwned
// too, wrapping the EACCES): OpenKeyFile on a key file there and a keyless
// KeyFile's Create answer ErrUnsafeKeyFile matching filesafe.ErrNotOwned
// and fs.ErrPermission, holding no key and no lease. A key directory this
// user owns and cannot search stays a plain permission error.
func TestForeignKeyDir(t *testing.T) {
	child := os.Getenv(nobodyChild) != ""
	if !child && os.Geteuid() == 0 {
		runAsNobody(t, "TestForeignKeyDir", func(t *testing.T, base string) {
			if err := os.Mkdir(filepath.Join(base, "closed"), 0o700); err != nil {
				t.Fatal(err)
			}
			writeKeyFile(t, filepath.Join(base, "closed"), "sealed-key/v1\n", 0o600)
		}, func(t *testing.T, base string) {
			if err := os.Mkdir(filepath.Join(base, "later"), 0o700); err != nil {
				t.Errorf("mkdir later: %v", err)
			}
		})
		return
	}
	// An unprivileged suite uses /root, another uid's directory it cannot
	// enter. The tree is the working directory: gosec's G703 taint analysis follows
	// a path read from the environment into the package's own os.Lstat.
	base, closed := "", "/root"
	if child {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatalf("Getwd: %v", err)
		}
		base, closed = wd, filepath.Join(wd, "closed")
	} else {
		checkForeignClosed(t, closed)
	}
	refused := []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned, fs.ErrPermission}
	t.Run("open", func(t *testing.T) {
		bothOpens(t, func(t *testing.T, open openFunc) {
			checkErr(t, open(t.Context(), filepath.Join(closed, "sealing.key")), closed, refused, nil)
		})
	})
	t.Run("Create", func(t *testing.T) {
		dir := filepath.Join(base, "later")
		var f *KeyFile
		if child {
			f = openKeyless(t, filepath.Join(dir, "sealing.key"))
			awaitParent(t)
		} else {
			// No directory can turn another user's after an unprivileged
			// OpenKeyFile, so this is the keyless KeyFile it answers where
			// nothing is at the path.
			dir = closed
			f = &KeyFile{path: filepath.Join(dir, "sealing.key"), st: &fileState{src: &keySource{}, closing: make(chan struct{})}}
			t.Cleanup(func() { _ = f.Close() })
		}
		checkErr(t, f.Create(t.Context()), dir, refused, []error{ErrKeyExists})
		if f.st.src.lease != nil {
			t.Error("the KeyFile holds the lease")
		}
		checkNoKey(t, f.Sealer())
	})
	t.Run("own directory it cannot search", func(t *testing.T) {
		bothOpens(t, func(t *testing.T, open openFunc) {
			// Under /tmp: the child inherits root's TMPDIR, which may be closed
			// to it, and cannot write its root-owned working directory.
			dir, err := os.MkdirTemp("/tmp", "sealed-own-")
			if err != nil {
				t.Fatalf("MkdirTemp: %v", err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700); _ = os.RemoveAll(dir) })
			path := writeKeyFile(t, dir, "sealed-key/v1\n", 0o600)
			if err := os.Chmod(dir, 0o600); err != nil {
				t.Fatalf("chmod %s: %v", dir, err)
			}
			checkErr(t, open(t.Context(), path), path, []error{fs.ErrPermission}, []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned})
		})
	})
}

// checkForeignClosed fails unless dir is a directory another uid owns
// that this uid cannot enter.
func checkForeignClosed(t *testing.T, dir string) {
	t.Helper()
	fi, err := os.Lstat(dir)
	if err != nil {
		t.Fatalf("Lstat(%s): %v", dir, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok || st.Uid == uint32(os.Geteuid()) {
		t.Fatalf("%s is %v, want another uid's directory", dir, fi.Mode())
	}
	if _, err := os.Lstat(filepath.Join(dir, "sealing.key")); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("Lstat in %s = %v, want a permission error: a directory this uid cannot enter", dir, err)
	}
}

// runAsNobody runs the test name again as nobody in base, a root-owned
// 0755 directory under /tmp, not the suite's TMPDIR, which may be closed to
// other users: build makes the tree in base first, and ready changes it
// when the child says it is ready (awaitParent). It fails unless the child
// reports the test passed, so a -test.run matching nothing cannot pass.
func runAsNobody(t *testing.T, name string, build, ready func(t *testing.T, base string)) {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "sealed-nobody-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatalf("chmod %s: %v", base, err)
	}
	build(t, base)
	bin := filepath.Join(base, "sealed.test")
	copyTestBinary(t, bin)
	cmd := exec.CommandContext(t.Context(), bin, "-test.v", "-test.count=1", "-test.run=^"+name+"$")
	cmd.Dir = base
	cmd.Env = append(os.Environ(), nobodyChild+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: nobodyUID, Gid: nobodyUID}}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the child as nobody: %v", err)
	}
	var out strings.Builder
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		out.WriteString(lines.Text() + "\n")
		if lines.Text() == nobodyReady {
			ready(t, base)
			_, _ = io.WriteString(stdin, "\n")
		}
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil || !strings.Contains(out.String(), "--- PASS: "+name+" ") {
		t.Errorf("the child as nobody = %v, output:\n%s%s", err, out.String(), stderr.String())
	}
}

// TestForeignKeyFile checks the refusal of a key file another user owns at
// 0600, which this user cannot open (open(2): EACCES), in a key directory
// this user owns: a keyless KeyFile's Create, once the file is at the
// path, and OpenKeyFile answer ErrUnsafeKeyFile matching fs.ErrPermission
// and naming the file's owner, as for another user's file this user can
// open; Create leaves the file, and neither holds the lease. Only root
// makes such a file, so an unprivileged suite has TestUnsafeKeyFile's
// stubbed open alone.
func TestForeignKeyFile(t *testing.T) {
	if os.Getenv(nobodyChild) == "" {
		if os.Geteuid() != 0 {
			t.Skip("only root makes another user's file; TestUnsafeKeyFile stubs the open")
		}
		// No privileged write goes through a name nobody controls: the file
		// is made in a directory only root enters, on the same filesystem,
		// and linked in, which fails on any entry at the name (link(2) EEXIST).
		runAsNobody(t, "TestForeignKeyFile", func(t *testing.T, base string) {
			dir := filepath.Join(base, "foreign")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(dir, nobodyUID, nobodyUID); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(base, "fixtures"), 0o700); err != nil {
				t.Fatal(err)
			}
			writeKeyFile(t, filepath.Join(base, "fixtures"), "sealed-key/v1\n", 0o600)
		}, func(t *testing.T, base string) {
			if err := linkFixture(filepath.Join(base, "fixtures", "sealing.key"), filepath.Join(base, "foreign", "sealing.key")); err != nil {
				t.Errorf("link the key file in: %v", err)
			}
		})
		return
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	path := filepath.Join(wd, "foreign", "sealing.key")
	refused := []error{ErrUnsafeKeyFile, fs.ErrPermission}
	const owned = "owned by uid 0"
	t.Run("Create", func(t *testing.T) {
		f := openKeyless(t, path)
		awaitParent(t)
		before, err := os.Lstat(path)
		if err != nil {
			t.Fatalf("Lstat: %v", err)
		}
		err = f.Create(t.Context())
		checkErr(t, err, path, append(refused, ErrKeyExists), nil)
		if !strings.Contains(err.Error(), owned) {
			t.Errorf("%q does not say %q", err, owned)
		}
		if after, lerr := os.Lstat(path); lerr != nil || !os.SameFile(before, after) {
			t.Errorf("Lstat after Create = %v; want root's file left", lerr)
		}
		if f.st.src.lease != nil {
			t.Error("the KeyFile holds the lease")
		}
		checkNoLease(t, path)
	})
	t.Run("open", func(t *testing.T) {
		bothOpens(t, func(t *testing.T, open openFunc) {
			err := open(t.Context(), path)
			checkErr(t, err, path, refused, []error{ErrKeyFileFormat})
			if !strings.Contains(err.Error(), owned) {
				t.Errorf("%q does not say %q", err, owned)
			}
			checkNoLease(t, path)
		})
	})
}

// linkFixture puts the root-made fixture src at dst, a name in a directory
// another user controls, without writing through that name.
func linkFixture(src, dst string) error { return os.Link(src, dst) }

// TestLinkFixture checks that linkFixture never writes over what another
// user put at its name: link(2) fails with EEXIST when the new name exists,
// so a canary there keeps its inode and bytes.
func TestLinkFixture(t *testing.T) {
	src := writeKeyFile(t, privateDir(t), "sealed-key/v1\n", 0o600)
	dst := filepath.Join(privateDir(t), "sealing.key")
	if err := os.WriteFile(dst, []byte("canary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := linkFixture(src, dst); !errors.Is(err, syscall.EEXIST) {
		t.Errorf("linkFixture over the canary = %v, want EEXIST", err)
	}
	after, err := os.Lstat(dst)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("Lstat(the canary) = %v; want the same file", err)
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "canary\n" {
		t.Errorf("the canary holds %q, %v; want it unchanged", data, err)
	}
}

// TestReadOnlyKeyDir checks a key directory the app's user cannot write
// (open(2) EACCES on a new name in it) holding a key file and its lock
// file: OpenKeyFile cannot write the key file again, so it answers
// ErrNotDurable matching fs.ErrPermission, with no key and no lease, and
// the key file is left as it was, while OpenKeyFileReadOnly, which writes
// nothing, opens it. Root writes there whatever the mode, so a
// root suite runs it as nobody (runAsNobody).
func TestReadOnlyKeyDir(t *testing.T) {
	child := os.Getenv(nobodyChild) != ""
	if !child && os.Geteuid() == 0 {
		runAsNobody(t, "TestReadOnlyKeyDir", func(t *testing.T, base string) {
			dir := filepath.Join(base, "ro")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := writeKeyFile(t, dir, keyFileText(t, "one key"), 0o600)
			if err := os.WriteFile(path+lockSuffix, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{dir, path, path + lockSuffix} {
				if err := os.Chown(name, nobodyUID, nobodyUID); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
		}, func(*testing.T, string) {})
		return
	}
	var dir string
	if child {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatalf("Getwd: %v", err)
		}
		dir = filepath.Join(wd, "ro")
	} else {
		dir = privateDir(t)
		path := writeKeyFile(t, dir, keyFileText(t, "one key"), 0o600)
		if err := os.WriteFile(path+lockSuffix, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	}
	path := filepath.Join(dir, "sealing.key")
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := OpenKeyFile(t.Context(), path)
	checkRefusal(t, f, err, path, []error{ErrNotDurable, fs.ErrPermission}, []error{ErrUnsafeKeyFile})
	checkNoLease(t, path)
	if after, err := os.Lstat(path); err != nil || !os.SameFile(before, after) {
		t.Errorf("Lstat(the key file) = %v; want the same file", err)
	}
	if got, want := openReadOnly(t, path).s.KeyIDs(), lineIDs(readKeyLines(t, path)); got != want {
		t.Errorf("OpenKeyFileReadOnly KeyIDs = %+v, want the file's %+v", got, want)
	}
}

// TestForeignKeyDirTaken checks a key directory another user took at 0700
// after Create, which this user can no longer search (path_resolution(7):
// EACCES): the lease check's refused lookup of the lock file is the
// directory's refusal, ErrUnsafeKeyFile matching filesafe.ErrNotOwned and
// fs.ErrPermission and naming it, from rotate and retire, keeping the keys;
// once the directory is this user's again, rotate writes. Only root takes a
// directory from another user, so an unprivileged suite has TestNotDurable's
// stubbed lookup alone.
func TestForeignKeyDirTaken(t *testing.T) {
	if os.Getenv(nobodyChild) == "" {
		if os.Geteuid() != 0 {
			t.Skip("only root takes another user's directory; TestNotDurable stubs the lookup")
		}
		taken := false
		runAsNobody(t, "TestForeignKeyDirTaken", func(t *testing.T, base string) {
			dir := filepath.Join(base, "taken")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(dir, nobodyUID, nobodyUID); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, base string) {
			owner := 0
			if taken {
				owner = nobodyUID
			}
			taken = !taken
			if err := os.Lchown(filepath.Join(base, "taken"), owner, owner); err != nil {
				t.Errorf("chown the key directory: %v", err)
			}
		})
		return
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	dir := filepath.Join(wd, "taken")
	f := createKeyFile(t, filepath.Join(dir, "sealing.key"))
	ids := f.Sealer().KeyIDs()
	awaitParent(t)
	for _, w := range []struct {
		name  string
		write func(context.Context) error
	}{{"rotate", f.rotate}, {"retire", f.retire}} {
		t.Run(w.name, func(t *testing.T) {
			checkErr(t, w.write(t.Context()), dir, []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned, fs.ErrPermission}, []error{ErrKeyFileChanged})
		})
	}
	checkSeals(t, f.Sealer(), ids)
	awaitParent(t)
	if err := f.rotate(t.Context()); err != nil {
		t.Fatalf("rotate with the directory given back: %v", err)
	}
}

// copyTestBinary copies the running test binary to bin at 0755. A copy
// written while another test forks can stay open in that child and fail
// the exec with ETXTBSY (https://go.dev/issue/22315).
func copyTestBinary(t *testing.T, bin string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("Executable: %v", err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("read the test binary: %v", err)
	}
	syscall.ForkLock.RLock()
	err = os.WriteFile(bin, data, 0o755)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatalf("copy the test binary: %v", err)
	}
}

// awaitParent tells runAsNobody the child is ready and waits until it has
// made later.
func awaitParent(t *testing.T) {
	t.Helper()
	if _, err := os.Stdout.WriteString(nobodyReady + "\n"); err != nil {
		t.Fatalf("telling the parent: %v", err)
	}
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		t.Fatalf("waiting for the parent: %v", err)
	}
}
