package systembin

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// withDirs points the directory set at dirs for the rest of the test. It
// reassigns a package var, so no test in this package calls t.Parallel.
func withDirs(t *testing.T, dirs ...string) {
	t.Helper()
	prev := systemDirs
	systemDirs = dirs
	t.Cleanup(func() { systemDirs = prev })
}

func writeExecutable(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("Setup: stage %s: %v", name, err)
	}
	return p
}

// assertRefused checks every entry point refuses name the same way, so a
// presence check never vouches for a file the spawn cannot find.
func assertRefused(t *testing.T, name string) {
	t.Helper()
	if got, err := Path(name); !errors.Is(err, ErrNotFound) || got != "" {
		t.Errorf("Path(%q) = (%q, %v), want (\"\", ErrNotFound)", name, got, err)
	}
	if Has(name) {
		t.Errorf("Has(%q) = true, want false", name)
	}
	if cmd, err := Command(t.Context(), name); !errors.Is(err, ErrNotFound) || cmd != nil {
		t.Errorf("Command(%q) = (%v, %v), want (nil, ErrNotFound)", name, cmd, err)
	}
}

// TestPath_AnswersOnlyFromTheSystemDirs is the property the module exists
// for: a name on PATH but absent from the directory set must miss, and a
// name in both must resolve to the set's copy.
func TestPath_AnswersOnlyFromTheSystemDirs(t *testing.T) {
	trusted, planted := t.TempDir(), t.TempDir()
	want := writeExecutable(t, trusted, "tar")
	writeExecutable(t, planted, "tar")
	writeExecutable(t, planted, "other")
	withDirs(t, trusted)
	t.Setenv("PATH", planted)

	if got, err := Path("tar"); err != nil || got != want {
		t.Errorf("Path(tar) = (%q, %v), want (%q, nil): the environment decided the answer", got, err, want)
	}
	assertRefused(t, "other")
}

// TestPath_RefusesRatherThanFallingBack pins the direction a miss takes: a
// PATH fallback at one call site would void the pin at every site.
func TestPath_RefusesRatherThanFallingBack(t *testing.T) {
	planted := t.TempDir()
	writeExecutable(t, planted, "tar")
	t.Setenv("PATH", planted)
	withDirs(t, t.TempDir())

	assertRefused(t, "tar")
}

// TestPath_RefusesANameThatIsNotBare stops the set being escaped through the
// argument: a separator would otherwise address any file through
// filepath.Join.
func TestPath_RefusesANameThatIsNotBare(t *testing.T) {
	outer := t.TempDir()
	trusted := filepath.Join(outer, "trusted")
	if err := os.Mkdir(trusted, 0o755); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if err := os.Mkdir(filepath.Join(trusted, "sub"), 0o755); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	writeExecutable(t, outer, "evil")
	writeExecutable(t, trusted, "tar")
	writeExecutable(t, filepath.Join(trusted, "sub"), "tar")
	withDirs(t, trusted)

	for _, bad := range []string{
		"", ".", "..", "../evil", "./tar", "sub/tar", "/bin/sh",
		filepath.Join(outer, "evil"), "sub" + string(filepath.Separator) + "tar",
	} {
		assertRefused(t, bad)
	}
}

// TestPath_RequiresARegularExecutableFile keeps the lookup from answering
// with something that cannot be spawned, where the caller would see an exec
// failure blamed on the binary rather than on the image.
func TestPath_RequiresARegularExecutableFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "adir"), 0o755); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "noexec"), []byte("x"), 0o644); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	want := writeExecutable(t, dir, "good")
	withDirs(t, dir)

	for _, bad := range []string{"adir", "noexec", "absent"} {
		assertRefused(t, bad)
	}
	if got, err := Path("good"); err != nil || got != want {
		t.Errorf("Path(good) = (%q, %v), want (%q, nil)", got, err, want)
	}
}

// TestPath_SearchesInOrder pins that the first directory wins, which makes
// the set an ordered preference rather than a bag.
func TestPath_SearchesInOrder(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	want := writeExecutable(t, first, "tar")
	writeExecutable(t, second, "tar")
	withDirs(t, first, second)

	if got, err := Path("tar"); err != nil || got != want {
		t.Errorf("Path(tar) = (%q, %v), want the first directory's %q", got, err, want)
	}
}

// TestPath_SkipsAnUnusableEntryInAnEarlierDir pins "first regular
// executable": a directory or a non-executable file of that name in /usr/bin
// does not hide the binary in /bin.
func TestPath_SkipsAnUnusableEntryInAnEarlierDir(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(first, "adir"), 0o755); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if err := os.WriteFile(filepath.Join(first, "noexec"), []byte("x"), 0o644); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	withDirs(t, first, second)

	for _, name := range []string{"adir", "noexec"} {
		want := writeExecutable(t, second, name)
		if got, err := Path(name); err != nil || got != want {
			t.Errorf("Path(%q) = (%q, %v), want the second directory's %q", name, got, err, want)
		}
	}
}

// TestPath_MissNamesTheDirectories keeps the refusal actionable: the reader
// learns which directories the image must provide the binary in.
func TestPath_MissNamesTheDirectories(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	withDirs(t, first, second)

	_, err := Path("tar")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Path(tar) = %v, want ErrNotFound", err)
	}
	for _, want := range []string{first, second} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Path(tar) error %q does not name %s", err, want)
		}
	}
}

// TestCommand_PinsArgv0 is the producer's contract: the command names a file
// in the set, never the bare name, and leaves the child's environment to the
// caller.
func TestCommand_PinsArgv0(t *testing.T) {
	dir := t.TempDir()
	want := writeExecutable(t, dir, "tar")
	withDirs(t, dir)

	cmd, err := Command(t.Context(), "tar", "-xf", "x.tar")
	if err != nil {
		t.Fatalf("Command(tar) = %v", err)
	}
	if cmd.Path != want {
		t.Errorf("cmd.Path = %q, want %q", cmd.Path, want)
	}
	if !slices.Equal(cmd.Args, []string{want, "-xf", "x.tar"}) {
		t.Errorf("cmd.Args = %q, want the resolved path then the arguments", cmd.Args)
	}
	if cmd.Err != nil {
		t.Errorf("cmd.Err = %v, want nil", cmd.Err)
	}
	if cmd.Env != nil {
		t.Errorf("cmd.Env holds %d entries, want nil so the caller states its own", len(cmd.Env))
	}
	if cmd.Cancel == nil {
		t.Error("cmd.Cancel is nil, so the context does not bound the child")
	}
}

// TestSearchPath_IsTheDirectorySet covers the child's own lookups: pinning
// argv[0] does not pin what a script child runs by bare name.
func TestSearchPath_IsTheDirectorySet(t *testing.T) {
	t.Setenv("PATH", "/planted")
	withDirs(t, "/first", "/second")

	want := "/first" + string(os.PathListSeparator) + "/second"
	if got := SearchPath(); got != want {
		t.Errorf("SearchPath() = %q, want %q", got, want)
	}
}

// TestSystemDirs_ProductionSetIsTheImageContract guards the default against a
// widening nobody meant, such as a writable tools directory or
// /usr/local/bin.
func TestSystemDirs_ProductionSetIsTheImageContract(t *testing.T) {
	if want := []string{"/usr/bin", "/bin"}; !slices.Equal(systemDirs, want) {
		t.Errorf("systemDirs = %q, want %q", systemDirs, want)
	}
}

// TestErrorHoldsNoName: a refusal's text never repeats the caller's name, which
// may be a path.
func TestErrorHoldsNoName(t *testing.T) {
	withDirs(t, t.TempDir())
	for _, name := range []string{"/etc/secret-dir/tool", "absent-tool-name"} {
		_, err := Path(name)
		if !errors.Is(err, ErrNotFound) || strings.Contains(err.Error(), name) {
			t.Errorf("Path(%q) error = %v, want ErrNotFound without the name", name, err)
		}
	}
}

func TestPath_RefusesAFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "afifo"), 0o755); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	withDirs(t, dir)

	assertRefused(t, "afifo")
}

// TestPath_FollowsSymlinksAndKeepsTheLinkName covers binaries shipped as links
// (xz's tools, every busybox applet): the target is judged, and argv[0] keeps
// the link's name, which a multi-call binary dispatches on.
func TestPath_FollowsSymlinksAndKeepsTheLinkName(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	target := writeExecutable(t, elsewhere, "busybox")
	link := filepath.Join(dir, "unxz")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	withDirs(t, dir)

	if got, err := Path("unxz"); err != nil || got != link {
		t.Errorf("Path(unxz) = (%q, %v), want the link %q", got, err, link)
	}
	cmd, err := Command(t.Context(), "unxz", "-c")
	if err != nil {
		t.Fatalf("Command(unxz) = %v", err)
	}
	if want := []string{link, "-c"}; !slices.Equal(cmd.Args, want) {
		t.Errorf("cmd.Args = %q, want %q", cmd.Args, want)
	}
}

func TestPath_RefusesALinkToSomethingUnusable(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "noexec"), []byte("x"), 0o644); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	for name, target := range map[string]string{
		"dangling": filepath.Join(elsewhere, "absent"),
		"todir":    elsewhere,
		"tonoexec": filepath.Join(elsewhere, "noexec"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatalf("Setup: %v", err)
		}
	}
	withDirs(t, dir)

	for _, name := range []string{"dangling", "todir", "tonoexec"} {
		assertRefused(t, name)
	}
}
