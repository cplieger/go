package webbundle_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/webbundle"
)

// pathFree fails t unless err matches target through errors.Is (a nil
// target is not checked), errors.As reaches no error type that holds a path,
// and the text names each of want and no path under root.
func pathFree(t testing.TB, err, target error, root string, want ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("got no error; want one naming %q", want)
	}
	if target != nil && !errors.Is(err, target) {
		t.Errorf("errors.Is(%q, %v) = false", err, target)
	}
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		t.Errorf("errors.As reaches a *fs.PathError in %q", err)
	}
	if _, ok := errors.AsType[*os.LinkError](err); ok {
		t.Errorf("errors.As reaches an *os.LinkError in %q", err)
	}
	if _, ok := errors.AsType[*os.SyscallError](err); ok {
		t.Errorf("errors.As reaches an *os.SyscallError in %q", err)
	}
	roots := []string{root}
	if resolved, rerr := filepath.EvalSymlinks(root); rerr == nil && resolved != root {
		roots = append(roots, resolved)
	}
	for _, r := range roots {
		if strings.Contains(err.Error(), r) {
			t.Errorf("error %q holds the absolute path %s", err, r)
		}
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q does not name %q", err, w)
		}
	}
}

// buildPathFree builds c, which must fail as pathFree checks, with root
// the directory holding Src and Out.
func buildPathFree(t testing.TB, c webbundle.Config, target error, want ...string) {
	t.Helper()
	_, err := webbundle.Build(c)
	pathFree(t, err, target, filepath.Dir(c.Src), want...)
}

// A build-time error names each file relative to Src or Out and reduces an
// operating-system error to its errno, so no absolute path reaches its text
// or a caller's errors.As.
func TestBuildErrorsNameNoAbsolutePath(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 300)
	for _, tc := range []struct {
		name   string
		edit   func(t *testing.T, c *webbundle.Config)
		unix   bool // Windows gives another errno
		target error
		want   []string
	}{
		{
			name: "PagesFileIsADirectory", unix: true, target: syscall.EISDIR, want: []string{"webbundle: pages.gen.ts: "},
			edit: func(t *testing.T, c *webbundle.Config) {
				p := filepath.Join(c.Src, "pages.gen.ts")
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(p, 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "MarkNameTooLong", unix: true, target: syscall.ENAMETOOLONG, want: []string{"Config.Brand.Mark brand/" + long},
			edit: func(_ *testing.T, c *webbundle.Config) { c.Brand.Mark = "brand/" + long + ".svg" },
		},
		{
			name: "ForbidItemNameTooLong", unix: true, target: syscall.ENAMETOOLONG, want: []string{"src/" + long},
			edit: func(_ *testing.T, c *webbundle.Config) { c.Entries[2].Forbid = []string{"src/" + long} },
		},
		{
			name: "OutUnderAFile", unix: true, target: syscall.ENOTDIR, want: []string{"webbundle: Config.Out: "},
			edit: func(t *testing.T, c *webbundle.Config) {
				file := filepath.Join(filepath.Dir(c.Src), "file")
				writeFiles(t, filepath.Dir(c.Src), files{"file": "x\n"})
				c.Out = filepath.Join(file, "out")
			},
		},
		{
			name: "OutNameTooLong", unix: true, target: syscall.ENAMETOOLONG, want: []string{"webbundle: Config.Out: "},
			edit: func(_ *testing.T, c *webbundle.Config) { c.Out = filepath.Join(filepath.Dir(c.Src), long, "out") },
		},
		{
			name: "PackageWithoutPackageJSON", target: fs.ErrNotExist, want: []string{"node_modules/@cplieger/fixture-a/package.json"},
			edit: func(t *testing.T, c *webbundle.Config) {
				if err := os.Remove(filepath.Join(c.Src, "node_modules/@cplieger/fixture-a/package.json")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "DanglingNoticeUnderSrc", target: fs.ErrNotExist, want: []string{"notices under Src: LICENSE: "},
			edit: func(t *testing.T, c *webbundle.Config) { symlink(t, c.Src, "gone", "LICENSE") },
		},
		{
			name: "EntryLinkedOutsideSrc", want: []string{"src/linked.css is a link to ../outside.css, outside Src"},
			edit: func(t *testing.T, c *webbundle.Config) {
				writeFiles(t, filepath.Dir(c.Src), files{"outside.css": ".x { color: blue; }\n"})
				symlink(t, c.Src, "../../outside.css", "src/linked.css")
				c.Entries[1].Path = "src/linked.css"
			},
		},
		{
			name: "ForbidItemLinkedOutsideSrc", want: []string{`Forbid item "src/linked" is a link to ../outside, outside Src`},
			edit: func(t *testing.T, c *webbundle.Config) {
				writeFiles(t, filepath.Dir(c.Src), files{"outside/x.js": "export const x = 1;\n"})
				symlink(t, c.Src, "../../outside", "src/linked")
				c.Entries[2].Forbid = []string{"src/linked"}
			},
		},
		{
			name: "PackageFileResolvesOutsideSrc", want: []string{"resolves to ../linked.js, outside Src"},
			edit: func(t *testing.T, c *webbundle.Config) {
				writeFiles(t, filepath.Dir(c.Src), files{"linked.js": "export const x = 1;\n"})
				symlink(t, c.Src, "../../../../linked.js", "node_modules/@cplieger/fixture-a/linked.js")
				c.Entries[2].Forbid = []string{"@cplieger/fixture-a/linked.js"}
			},
		},
		{
			name: "SrcMissing", want: []string{"webbundle: Config.Src does not exist"},
			edit: func(_ *testing.T, c *webbundle.Config) { c.Src = filepath.Join(filepath.Dir(c.Src), "gone") },
		},
		{
			name: "SrcNameTooLong", unix: true, target: syscall.ENAMETOOLONG, want: []string{"webbundle: Config.Src: "},
			edit: func(_ *testing.T, c *webbundle.Config) { c.Src = filepath.Join(filepath.Dir(c.Src), long, "src") },
		},
		{
			name: "SrcLinkLoop", unix: true, target: syscall.ELOOP, want: []string{"webbundle: Config.Src: "},
			edit: func(t *testing.T, c *webbundle.Config) {
				symlink(t, filepath.Dir(c.Src), "loop", "loop")
				c.Src = filepath.Join(filepath.Dir(c.Src), "loop")
			},
		},
		{
			name: "SrcIsFile", want: []string{"webbundle: Config.Src is not a directory"},
			edit: func(_ *testing.T, c *webbundle.Config) { c.Src = filepath.Join(c.Src, "index.html") },
		},
		{
			name: "ForbidItemPackageLinkLoop", unix: true, target: syscall.ELOOP, want: []string{`Forbid item "src" node_modules/src: `},
			edit: func(t *testing.T, c *webbundle.Config) {
				symlink(t, c.Src, "src", "node_modules/src")
				c.Entries[2].Forbid = []string{"src"}
			},
		},
		{
			name: "OutIsSrc", want: []string{"webbundle: Config.Out and Config.Src overlap"},
			edit: func(_ *testing.T, c *webbundle.Config) { c.Out = c.Src },
		},
		{
			name: "OutIsFile", want: []string{"webbundle: Config.Out is not a directory"},
			edit: func(_ *testing.T, c *webbundle.Config) { c.Out = filepath.Join(c.Src, "index.html") },
		},
		{
			name: "OutHoldsAGitCheckout", want: []string{"webbundle: Config.Out holds .git, a Git checkout"},
			edit: func(t *testing.T, c *webbundle.Config) {
				writeFiles(t, c.Out, files{".git/HEAD": "ref: refs/heads/main\n"})
			},
		},
		{
			name: "OutHoldsGoSource", want: []string{"webbundle: Config.Out holds embed.go, a .go file"},
			edit: func(t *testing.T, c *webbundle.Config) { writeFiles(t, c.Out, files{"embed.go": "package webui\n"}) },
		},
		{
			name: "OutGitignoreNotRegular", want: []string{"webbundle: Config.Out .gitignore is not a regular file"},
			edit: func(t *testing.T, c *webbundle.Config) { writeFiles(t, c.Out, files{".gitignore/x": "x\n"}) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.unix && runtime.GOOS == "windows" {
				t.Skip("Windows gives another errno")
			}
			c := newFixture(t, nil)
			tc.edit(t, &c)
			buildPathFree(t, c, tc.target, tc.want...)
		})
	}
}

func TestBuildStyleErrorsNameNoAbsolutePath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFiles(t, root, files{"file": "x\n"})
	_, err := webbundle.BuildStyle(webbundle.Stylesheet{Src: filepath.Join(root, "gone"), Path: "a.css"})
	pathFree(t, err, nil, root, "webbundle: Stylesheet.Src does not exist")
	_, err = webbundle.BuildStyle(webbundle.Stylesheet{Src: filepath.Join(root, "file"), Path: "a.css"})
	pathFree(t, err, nil, root, "webbundle: Stylesheet.Src is not a directory")
}
