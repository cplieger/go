package filesafe

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

// Root passes every permission check these tests depend on, so a root suite
// runs them again in a copy of the test binary as nobody, over a tree whose
// path it names in nobodyBase. Linux only: the unprivileged fixtures are
// /root and /, which other systems lay out differently.
const (
	nobodyUID   = 65534
	nobodyBase  = "FILESAFE_TEST_NOBODY_BASE"
	nobodyReady = "filesafe-test: waiting for the parent"
)

// asNobody runs the rest of the calling top-level test without privilege. It
// returns the fixture tree's base and true in the child, "" and true in a
// suite that already runs unprivileged, and false in a root suite once it has
// built the tree with setup and run the test as nobody, calling between when
// the child calls awaitParent.
func asNobody(t *testing.T, setup func(t *testing.T, base string), between func(base string)) (string, bool) {
	t.Helper()
	if base := os.Getenv(nobodyBase); base != "" {
		return base, true
	}
	if os.Geteuid() != 0 {
		return "", true
	}
	base, bin := nobodyTree(t)
	setup(t, base)
	runAsNobody(t, bin, base, between)
	return "", false
}

// nobodyTree makes a root-owned 0755 directory under /tmp, not the suite's
// TMPDIR, which may be closed to every other user, and copies the test binary
// into it.
func nobodyTree(t *testing.T) (base, bin string) {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "filesafe-nobody-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatalf("chmod %s: %v", base, err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("Executable: %v", err)
	}
	bin = filepath.Join(base, "filesafe.test")
	// A copy written while another test forks can stay open in that child and
	// fail this exec with ETXTBSY (https://go.dev/issue/22315).
	syscall.ForkLock.RLock()
	err = copyExecutable(exe, bin)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatalf("copying the test binary: %v", err)
	}
	return base, bin
}

func copyExecutable(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}

// runAsNobody runs the calling test in bin as nobody and fails unless the
// child reports it passed, so a -test.run that matches nothing cannot pass.
func runAsNobody(t *testing.T, bin, base string, between func(base string)) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, "-test.v", "-test.count=1",
		"-test.run=^"+regexp.QuoteMeta(t.Name())+"$")
	cmd.Dir = base
	cmd.Env = append(os.Environ(), nobodyBase+"="+base)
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
			if between != nil {
				between(base)
			}
			_, _ = io.WriteString(stdin, "\n")
		}
	}
	_ = stdin.Close()
	err = cmd.Wait()
	if err != nil || !strings.Contains(out.String(), "--- PASS: "+t.Name()+" ") {
		t.Errorf("the child as nobody = %v, output:\n%s%s", err, out.String(), stderr.String())
	}
}

// awaitParent tells runAsNobody the child is ready for between and waits for
// it to have run.
func awaitParent(t *testing.T) {
	t.Helper()
	if _, err := os.Stdout.WriteString(nobodyReady + "\n"); err != nil {
		t.Fatalf("telling the parent: %v", err)
	}
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		t.Fatalf("waiting for the parent: %v", err)
	}
}

// closedForeignDirs builds, for a root suite, two root-owned directories a
// nobody child can neither list nor, at 0700, enter.
func closedForeignDirs(t *testing.T, base string) {
	mkdirExact(t, filepath.Join(base, "foreign"), 0o700)
	mkdirExact(t, filepath.Join(base, "foreign-711"), 0o711)
}

// closedForeign answers the directory holding the closed foreign directories
// and their names: closedForeignDirs' in the child, and /root, which every
// Linux keeps at 0700 for root, in an unprivileged suite.
func closedForeign(t *testing.T, base string) (string, []string) {
	t.Helper()
	if base != "" {
		return base, []string{"foreign", "foreign-711"}
	}
	const dir = "/root"
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 || ownerErr(fi, dir) == nil {
		t.Fatalf("Lstat(%s) = (%v, %v), want another uid's directory closed to group and other", dir, fi, err)
	}
	return "/", []string{"root"}
}

func assertNotOwnedAtOpen(t *testing.T, call string, err error, name string) {
	t.Helper()
	assertNotOwned(t, call, err, name)
	if !errors.Is(err, syscall.EACCES) || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("%s = %v, want it to wrap the open's EACCES", call, err)
	}
}

func assertPlainPermission(t *testing.T, call string, err error) {
	t.Helper()
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("%s = %v, want fs.ErrPermission", call, err)
	}
	if errors.Is(err, ErrNotOwned) || errors.Is(err, ErrParentNotSynced) || errors.Is(err, ErrRaced) {
		t.Errorf("%s = %v, want none of ErrNotOwned, ErrParentNotSynced and ErrRaced", call, err)
	}
}

// ownWorkspace builds, for a root suite, the directory nobody owns where the
// child makes the fixtures it must own.
func ownWorkspace(t *testing.T, base string) {
	dir := filepath.Join(base, "own")
	mkdirExact(t, dir, 0o700)
	if err := os.Chown(dir, nobodyUID, nobodyUID); err != nil {
		t.Fatalf("chown %s: %v", dir, err)
	}
}

// ownDir answers a directory the running uid owns: ownWorkspace's in the
// child, a fresh temporary directory in an unprivileged suite.
func ownDir(t *testing.T, base string) string {
	t.Helper()
	if base == "" {
		return t.TempDir()
	}
	return filepath.Join(base, "own")
}

// closeDir sets dir to mode 0 and gives it back its mode at cleanup, so the
// suite can remove what it holds.
func closeDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatalf("chmod %s to 0: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

// rootOwnedDir answers a directory root owns and the running uid can search:
// the tree's base in the child, / in an unprivileged suite.
func rootOwnedDir(base string) string {
	if base == "" {
		return "/"
	}
	return base
}

// linkedRoot makes dir at 0700 and opens a root on it through a symlink, so
// the test can repoint the root's path while the root keeps dir.
func linkedRoot(t *testing.T, dir string) (root *os.Root, link string) {
	t.Helper()
	mkdirExact(t, dir, 0o700)
	link = dir + ".link"
	if err := os.Symlink(dir, link); err != nil {
		t.Fatalf("symlink %s: %v", link, err)
	}
	return mustOpenRoot(t, link), link
}

func repoint(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Remove(link); err != nil {
		t.Fatalf("remove %s: %v", link, err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s to %s: %v", link, target, err)
	}
}

func TestOpenPrivateDir_RefusesAClosedForeignDirAsNotOwned(t *testing.T) {
	base, ok := asNobody(t, closedForeignDirs, nil)
	if !ok {
		return
	}
	parent, names := closedForeign(t, base)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(parent, name)
			_, err := judged(OpenPrivateDir(dir))
			assertNotOwnedAtOpen(t, "OpenPrivateDir("+dir+")", err, dir)
		})
	}
}

func TestCheckDataDir_RefusesAClosedForeignDirAsNotOwned(t *testing.T) {
	base, ok := asNobody(t, closedForeignDirs, nil)
	if !ok {
		return
	}
	parent, names := closedForeign(t, base)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(parent, name)
			assertNotOwnedAtOpen(t, "CheckDataDir("+dir+")", errOf(CheckDataDir(dir)), dir)
		})
	}
}

func TestCheckDataDirInRoot_RefusesAClosedForeignDirAsNotOwned(t *testing.T) {
	base, ok := asNobody(t, closedForeignDirs, nil)
	if !ok {
		return
	}
	parent, names := closedForeign(t, base)
	root := mustOpenRoot(t, parent)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			assertNotOwnedAtOpen(t, "CheckDataDirInRoot("+parent+", "+name+")", errOf(CheckDataDirInRoot(root, name)), name)
		})
	}
}

// The child opens a root over each directory while nobody owns it, and the
// parent then hands both to root: at 0700 nothing inside can be looked up,
// and at 0711 nothing can be listed. Every rooted directory form judges "."
// alike.
func TestRootedDirForms_RefuseTheirOwnDirectoryOnceAnotherUidOwnsIt(t *testing.T) {
	setup := func(t *testing.T, base string) {
		for _, name := range []string{"mine", "mine-711"} {
			dir := filepath.Join(base, name)
			mkdirExact(t, dir, 0o700)
			if err := os.Chown(dir, nobodyUID, nobodyUID); err != nil {
				t.Fatalf("chown %s: %v", dir, err)
			}
		}
	}
	between := func(base string) {
		for _, name := range []string{"mine", "mine-711"} {
			if err := os.Chown(filepath.Join(base, name), 0, 0); err != nil {
				t.Errorf("chown %s back to root: %v", name, err)
			}
		}
		if err := os.Chmod(filepath.Join(base, "mine-711"), 0o711); err != nil {
			t.Errorf("chmod mine-711: %v", err)
		}
	}
	base, ok := asNobody(t, setup, between)
	if !ok {
		return
	}
	if base == "" {
		// Unprivileged, no root this process can open can be taken from it,
		// so this pins only the verdict on an open root another uid owns.
		for _, form := range rootedDirForms {
			if err := form.call(mustOpenRoot(t, "/"), "."); !errors.Is(err, ErrNotOwned) {
				t.Errorf("%s(/, .) = %v, want ErrNotOwned", form.name, err)
			}
		}
		return
	}
	roots := map[string]*os.Root{}
	for _, name := range []string{"mine", "mine-711"} {
		roots[name] = mustOpenRoot(t, filepath.Join(base, name))
		if _, err := CheckDataDirInRoot(roots[name], "."); err != nil {
			t.Fatalf("CheckDataDirInRoot(%s, .) while nobody owns it = %v, want nil", name, err)
		}
	}
	awaitParent(t)
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			// With no search left, root's own handle cannot be looked up, so
			// the open's refusal stands alone; at 0711 the lookup passes and
			// the open of "." is what is refused.
			assertPlainPermission(t, form.name+"(mine, .)", form.call(roots["mine"], "."))
			assertNotOwnedAtOpen(t, form.name+"(mine-711, .)", form.call(roots["mine-711"], "."), ".")
		})
	}
}

// A parent this process cannot read or enter is not the directory asked
// about, so it stays a permission error and never becomes ErrNotOwned, even
// when another uid owns it.
func TestPrivateDir_AnswersAPermissionErrorForAParentItCannotRead(t *testing.T) {
	setup := func(t *testing.T, base string) {
		closedForeignDirs(t, base)
		parent := filepath.Join(base, "traverse-only")
		mkdirExact(t, parent, 0o700)
		if err := os.Chown(parent, nobodyUID, nobodyUID); err != nil {
			t.Fatalf("chown %s: %v", parent, err)
		}
		if err := os.Chmod(parent, 0o300); err != nil {
			t.Fatalf("chmod %s: %v", parent, err)
		}
	}
	base, ok := asNobody(t, setup, nil)
	if !ok {
		return
	}
	traverseOnly := filepath.Join(base, "traverse-only")
	if base == "" {
		traverseOnly = filepath.Join(t.TempDir(), "traverse-only")
		mkdirExact(t, traverseOnly, 0o300)
		t.Cleanup(func() { _ = os.Chmod(traverseOnly, 0o700) })
	}
	rootDir, names := closedForeign(t, base)
	foreign := filepath.Join(rootDir, names[0])

	t.Run("OpenPrivateDir under a traverse-only parent", func(t *testing.T) {
		dir := filepath.Join(traverseOnly, "credentials")
		_, err := judged(OpenPrivateDir(dir))
		assertPlainPermission(t, "OpenPrivateDir("+dir+")", err)
	})
	t.Run("OpenPrivateDir under a closed foreign parent", func(t *testing.T) {
		dir := filepath.Join(foreign, "credentials")
		_, err := judged(OpenPrivateDir(dir))
		assertPlainPermission(t, "OpenPrivateDir("+dir+")", err)
	})
	t.Run("CheckDataDir under a closed foreign parent", func(t *testing.T) {
		dir := filepath.Join(foreign, "credentials")
		assertPlainPermission(t, "CheckDataDir("+dir+")", errOf(CheckDataDir(dir)))
	})
	t.Run("CheckDataDirInRoot under a closed foreign parent", func(t *testing.T) {
		name := filepath.Join(names[0], "credentials")
		assertPlainPermission(t, "CheckDataDirInRoot("+name+")", errOf(CheckDataDirInRoot(mustOpenRoot(t, rootDir), name)))
	})
}

// A directory the caller owns whose own mode shuts the caller out stays a
// permission error: ErrNotOwned names only a refusal by another uid's mode.
func TestPrivateDir_AnswersAPermissionErrorForAClosedDirItOwns(t *testing.T) {
	base, ok := asNobody(t, ownWorkspace, nil)
	if !ok {
		return
	}
	own := ownDir(t, base)
	closed := filepath.Join(own, "closed")
	mkdirExact(t, closed, 0o700)
	rootDir := filepath.Join(own, "root")
	mkdirExact(t, rootDir, 0o700)
	ownRoot := mustOpenRoot(t, own)
	closedRoot := mustOpenRoot(t, rootDir)
	closeDir(t, closed)
	closeDir(t, rootDir)

	t.Run("OpenPrivateDir", func(t *testing.T) {
		_, err := judged(OpenPrivateDir(closed))
		assertPlainPermission(t, "OpenPrivateDir("+closed+")", err)
	})
	t.Run("CheckDataDir", func(t *testing.T) {
		assertPlainPermission(t, "CheckDataDir("+closed+")", errOf(CheckDataDir(closed)))
	})
	t.Run("CheckDataDirInRoot on a child", func(t *testing.T) {
		assertPlainPermission(t, "CheckDataDirInRoot("+own+", closed)", errOf(CheckDataDirInRoot(ownRoot, "closed")))
	})
	t.Run("CheckDataDirInRoot on its own directory", func(t *testing.T) {
		assertPlainPermission(t, "CheckDataDirInRoot("+rootDir+", .)", errOf(CheckDataDirInRoot(closedRoot, ".")))
	})
}

// "." on a root closed to the caller is judged from root's own handle, so a
// path repointed at another uid's directory changes nothing.
func TestRootedDirForms_JudgeAClosedRootFromItsOwnHandle(t *testing.T) {
	base, ok := asNobody(t, ownWorkspace, nil)
	if !ok {
		return
	}
	dir := filepath.Join(ownDir(t, base), "mine")
	root, link := linkedRoot(t, dir)
	closeDir(t, dir)
	repoint(t, link, rootOwnedDir(base))
	for _, form := range rootedDirForms {
		assertPlainPermission(t, form.name+"("+link+", .)", form.call(root, "."))
	}
}

// A refused open is classified from a lookup taken after it, not from the
// lstat before it, so an owner change in between names the refusal.
func TestCheckDataDirInRoot_ClassifiesARefusedOpenByALookupAfterIt(t *testing.T) {
	setup := func(t *testing.T, base string) {
		ownWorkspace(t, base)
		dir := filepath.Join(base, "own", "turned")
		mkdirExact(t, dir, 0o700)
		if err := os.Chown(dir, nobodyUID, nobodyUID); err != nil {
			t.Fatalf("chown %s: %v", dir, err)
		}
	}
	between := func(base string) {
		if err := os.Chown(filepath.Join(base, "own", "turned"), 0, 0); err != nil {
			t.Errorf("chown turned to root: %v", err)
		}
	}
	base, ok := asNobody(t, setup, between)
	if !ok {
		return
	}
	if base == "" {
		// Unprivileged, no directory can be handed to another uid.
		return
	}
	own := ownDir(t, base)
	root := mustOpenRoot(t, own)
	withPinOpenHook(t, func(string) { awaitParent(t) })
	assertNotOwnedAtOpen(t, "CheckDataDirInRoot("+own+", turned)", errOf(CheckDataDirInRoot(root, "turned")), "turned")
}

// A refused open of a name swapped since its Lstat is ErrRaced, the refusal a
// retry can cure, even when the open's errno is a permission error.
func TestCheckDataDirInRoot_AnswersErrRacedForANameSwappedBeforeARefusedOpen(t *testing.T) {
	base, ok := asNobody(t, ownWorkspace, nil)
	if !ok {
		return
	}
	own := ownDir(t, base)
	dir := filepath.Join(own, "swapped")
	moved := filepath.Join(own, "swapped-away")
	for _, d := range []string{dir, moved} {
		t.Cleanup(func() { _ = os.RemoveAll(d) })
		t.Cleanup(func() { _ = os.Chmod(d, 0o700) })
	}
	mkdirExact(t, dir, 0)
	root := mustOpenRoot(t, own)
	withPinOpenHook(t, func(string) {
		mustRename(t, dir, moved)
		mkdirExact(t, dir, 0)
	})
	_, err := CheckDataDirInRoot(root, "swapped")
	if !errors.Is(err, ErrRaced) || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("CheckDataDirInRoot(%s, swapped) = %v, want ErrRaced wrapping fs.ErrPermission", own, err)
	}
}

// A closed root whose directory moved off its path can only be refused: the
// path then names nothing, or a directory the root does not hold, and neither
// can turn the refusal into a pass.
func TestCheckDataDirInRoot_RefusesAClosedRootWhoseDirectoryMoved(t *testing.T) {
	base, ok := asNobody(t, ownWorkspace, nil)
	if !ok {
		return
	}
	own := ownDir(t, base)
	for name, refill := range map[string]func(t *testing.T, path string){
		"nothing at its path": func(*testing.T, string) {},
		"a private directory it owns at its path": func(t *testing.T, path string) {
			mkdirExact(t, path, 0o700)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(own, "moving")
			mkdirExact(t, dir, 0o700)
			root := mustOpenRoot(t, dir)
			away, err := os.MkdirTemp(own, "away-")
			if err != nil {
				t.Fatalf("MkdirTemp: %v", err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(away) })
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			moved := filepath.Join(away, "moving")
			mustRename(t, dir, moved)
			closeDir(t, moved)
			refill(t, dir)
			assertPlainPermission(t, "CheckDataDirInRoot(moved root, .)", errOf(CheckDataDirInRoot(root, ".")))
		})
	}
}

// assertNotOwned requires err to be a *NotOwnedError naming name, owned by
// root and compared with the effective uid.
func assertNotOwned(t *testing.T, call string, err error, name string) {
	t.Helper()
	if !errors.Is(err, ErrNotOwned) {
		t.Errorf("%s = %v, want it to match ErrNotOwned", call, err)
	}
	no, ok := errors.AsType[*NotOwnedError](err)
	if !ok {
		t.Fatalf("%s = %v, want a *NotOwnedError", call, err)
	}
	if no.Name() != name || no.Owner != 0 || no.EUID != uidOf(os.Geteuid()) {
		t.Errorf("%s: NotOwnedError = %+v, want {Name: %s, Owner: 0, EUID: %d}", call, *no, name, uidOf(os.Geteuid()))
	}
}

// A root-owned 0755 directory opens for any uid, so each check reaches the
// owner comparison on its open handle; the parent then hands the directory
// to nobody, which must not change a refusal already returned.
func TestNotOwnedError_CarriesBothUidsEachPrivateDirCheckCompared(t *testing.T) {
	setup := func(t *testing.T, base string) { mkdirExact(t, filepath.Join(base, "foreign"), 0o755) }
	between := func(base string) {
		if err := os.Chown(filepath.Join(base, "foreign"), nobodyUID, nobodyUID); err != nil {
			t.Errorf("chown foreign to nobody: %v", err)
		}
	}
	base, ok := asNobody(t, setup, between)
	if !ok {
		return
	}
	dir, rootDir, name := "/", "/", "."
	if base != "" {
		dir, rootDir, name = filepath.Join(base, "foreign"), base, "foreign"
	}
	got := []struct {
		err        error
		call, name string
	}{
		{errOf(judged(OpenPrivateDir(dir))), "OpenPrivateDir", dir},
		{errOf(CheckDataDir(dir)), "CheckDataDir", dir},
		{errOf(CheckDataDirInRoot(mustOpenRoot(t, rootDir), name)), "CheckDataDirInRoot", name},
	}
	msgs := make([]string, len(got))
	for i, g := range got {
		assertNotOwned(t, g.call, g.err, g.name)
		msgs[i] = g.err.Error()
	}
	if base == "" {
		return
	}
	awaitParent(t)
	for i, g := range got {
		assertNotOwned(t, g.call+" after the chown", g.err, g.name)
		if g.err.Error() != msgs[i] {
			t.Errorf("%s message after the chown = %q, want %q unchanged", g.call, g.err.Error(), msgs[i])
		}
	}
}

// Without CAP_FSETID, fchmod drops setgid from a file whose group the caller
// is not in (chmod(2)), so EnforceMode reads back less than it asked for.
// Only root can make such a file for an unprivileged child.
func TestModeNotStoredError_CarriesBothModesEnforceModeCompared(t *testing.T) {
	setup := func(t *testing.T, base string) {
		ownWorkspace(t, base)
		path := filepath.Join(base, "own", "f")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(path, nobodyUID, 0); err != nil {
			t.Fatal(err)
		}
	}
	base, ok := asNobody(t, setup, nil)
	if !ok {
		return
	}
	if base == "" {
		t.Skip("needs a file whose group the process is not in, which only a root suite can make")
	}
	path := filepath.Join(base, "own", "f")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	stored, err := EnforceMode(f, os.ModeSetgid|0o600)
	if !errors.Is(err, ErrModeNotStored) {
		t.Errorf("EnforceMode = %v, want it to match ErrModeNotStored", err)
	}
	mn, ok := errors.AsType[*ModeNotStoredError](err)
	if !ok {
		t.Fatalf("EnforceMode = %v, want a *ModeNotStoredError", err)
	}
	if mn.Name() != path || mn.Requested != os.ModeSetgid|0o600 || mn.Stored != 0o600 || stored != 0o600 {
		t.Errorf("ModeNotStoredError = %+v, stored %v; want {Name: %s, Requested: setgid 0600, Stored: 0600}", *mn, stored, path)
	}
	want := "filesafe: filesystem did not store the requested mode: asked for 02600, filesystem stored 0600"
	if err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if err := f.Chmod(0o644); err != nil {
		t.Fatal(err)
	}
	if mn.Stored != 0o600 || mn.Requested != os.ModeSetgid|0o600 {
		t.Errorf("after chmod 0644: ModeNotStoredError = %+v, want the modes EnforceMode compared", *mn)
	}
}
