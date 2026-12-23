package importrules

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// plant copies the planted modules into a fresh directory whose name holds
// a space, gives each its go.mod and points the first at the second, and
// returns the first's root.
func plant(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "a dir")
	for _, name := range []string{"planted", "dep"} {
		dst := filepath.Join(dir, name)
		if err := os.CopyFS(dst, os.DirFS(filepath.Join("testdata", name))); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dst, "go.mod.planted"), filepath.Join(dst, "go.mod")); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(dir, "planted")
	f, err := os.OpenFile(filepath.Join(root, "go.mod"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("\nreplace example.com/dep => " + strconv.Quote(filepath.Join(dir, "dep")) + "\n"); err != nil {
		t.Fatal(err)
	}
	return root
}

var (
	linux   = []build{{goos: "linux"}}
	windows = []build{{goos: "linux"}, {goos: "windows"}}
	tagged  = []build{{goos: "linux"}, {goos: "linux", tags: []string{"planted"}}}
)

func TestCheck(t *testing.T) {
	root := plant(t)
	const inner = "example.com/dep/inner"
	tests := []struct {
		name   string
		rules  []Rule
		builds []build
		want   []string
	}{
		{
			"direct violation and an allowed importer",
			[]Rule{OnlyFrom("./secret", "./allowed")},
			linux,
			[]string{"rogue imports secret (rules[0] OnlyFrom)"},
		},
		{
			"reason",
			[]Rule{OnlyFrom("./secret", "./allowed").Because("only allowed holds the secret")},
			linux,
			[]string{"rogue imports secret (rules[0] OnlyFrom: only allowed holds the secret)"},
		},
		{
			"tree target, its own members exempt",
			[]Rule{OnlyFrom("./tree/...", "./allowed")},
			linux,
			[]string{"treeuser imports tree/b (rules[0] OnlyFrom)"},
		},
		{
			"test-only import",
			[]Rule{OnlyFrom("./testtarget")},
			linux,
			[]string{"testonly imports testtarget (rules[0] OnlyFrom)"},
		},
		{"test-only import under Production", []Rule{OnlyFrom("./testtarget").Production()}, linux, nil},
		{
			"tagged and other-GOOS files caught by the walk",
			[]Rule{OnlyFrom("./walktarget")},
			linux,
			[]string{"goos imports walktarget (rules[0] OnlyFrom)", "tagged imports walktarget (rules[0] OnlyFrom)"},
		},
		{
			"two-hop reach names its path",
			[]Rule{NeverReach("./store", "./reach/a")},
			linux,
			[]string{"reach/a reaches store through reach/b (rules[0] NeverReach)"},
		},
		{"windows-only first edge unseen in the linux build", []Rule{NeverReach("./store", "./winreach/a")}, linux, nil},
		{
			"windows-only first edge in a windows build",
			[]Rule{NeverReach("./store", "./winreach/a")},
			windows,
			[]string{"winreach/a reaches store through winreach/b (rules[0] NeverReach)"},
		},
		{
			"tagged reach only in a tagged build",
			[]Rule{NeverReach("./walktarget", "./goos", "./tagged")},
			tagged,
			[]string{"tagged reaches walktarget (rules[0] NeverReach)"},
		},
		{
			"module scope reports only the module's importer",
			[]Rule{OnlyFrom(inner, "./allowed")},
			linux,
			[]string{"depuser imports a package outside the module (rules[0] OnlyFrom)"},
		},
		{
			"in dependencies, a dependency as the importer",
			[]Rule{OnlyFrom(inner, "example.com/dep/gate").InDependencies()},
			linux,
			[]string{
				"a package outside the module imports a package outside the module (rules[0] OnlyFrom, in dependencies)",
				"a package outside the module imports a package outside the module (rules[0] OnlyFrom, in dependencies)",
				"depuser imports a package outside the module (rules[0] OnlyFrom, in dependencies)",
			},
		},
		{
			"a reach through two outside packages names each",
			[]Rule{NeverReach(inner, "./reachdep")},
			linux,
			[]string{"reachdep reaches a package outside the module through a package outside the module, a package outside the module (rules[0] NeverReach)"},
		},
		{
			"not from",
			[]Rule{NotFrom("./nftarget", "./banned/...")},
			linux,
			[]string{"banned/x imports nftarget (rules[0] NotFrom)"},
		},
		{
			"only imports, both sides",
			[]Rule{OnlyImports("./closed/...", "./allowedlib")},
			linux,
			[]string{"closed/bad imports other (rules[0] OnlyImports)", "closed/good imports other (rules[0] OnlyImports)"},
		},
		{
			"only imports under Production",
			[]Rule{OnlyImports("./closed/...", "./allowedlib").Production()},
			linux,
			[]string{"closed/bad imports other (rules[0] OnlyImports, production)"},
		},
		{"only imports, every import allowed", []Rule{OnlyImports("./closed/good", "./allowedlib", "./closed/bad").Production()}, linux, nil},
		{
			"external test package and a p_test directory",
			[]Rule{OnlyFrom("./xtarget")},
			linux,
			[]string{"ptest/p_test imports xtarget (rules[0] OnlyFrom)", "xtest imports xtarget (rules[0] OnlyFrom)"},
		},
		{
			"external test package under Production",
			[]Rule{OnlyFrom("./xtarget").Production()},
			linux,
			[]string{"ptest/p_test imports xtarget (rules[0] OnlyFrom, production)"},
		},
		{
			"stale importer",
			[]Rule{OnlyFrom("./secret", "./allowed", "./gone")},
			linux,
			[]string{
				"rogue imports secret (rules[0] OnlyFrom)",
				"rules[0] OnlyFrom: importer pattern 2 matches no package the rule checks",
			},
		},
		{
			"stale only-imports package",
			[]Rule{OnlyImports("./gone")},
			linux,
			[]string{"rules[0] OnlyImports: the package pattern matches no package the rule checks"},
		},
		{
			"stale from",
			[]Rule{NeverReach("./store", "./gone/...")},
			linux,
			[]string{"rules[0] NeverReach: from pattern 1 matches no package the rule checks"},
		},
		{
			"a dependency is no importer of a module rule",
			[]Rule{OnlyFrom(inner, "example.com/dep/gate")},
			linux,
			[]string{
				"depuser imports a package outside the module (rules[0] OnlyFrom)",
				"rules[0] OnlyFrom: importer pattern 1 matches no package the rule checks",
			},
		},
		{
			"stale in-dependencies importer",
			[]Rule{OnlyFrom("example.com/dep/gate", "example.com/nodep").InDependencies()},
			linux,
			[]string{
				"depuser imports a package outside the module (rules[0] OnlyFrom, in dependencies)",
				"rules[0] OnlyFrom, in dependencies: importer pattern 1 matches no package the rule checks",
			},
		},
		{
			"an in-dependencies importer only the walk sees",
			[]Rule{OnlyFrom("./walktarget", "./tagged").InDependencies()},
			linux,
			[]string{"goos imports walktarget (rules[0] OnlyFrom, in dependencies)"},
		},
		{"a target may match nothing", []Rule{NeverReach("example.com/retired", "./...")}, linux, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := check(t.Context(), root, tt.rules, tt.builds)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("findings:\n got %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestCheckRefuses(t *testing.T) {
	tests := []struct {
		name  string
		rules []Rule
		want  string
	}{
		{"no rule", nil, "no rule"},
		{"the zero rule", []Rule{{}}, "rules[0]: the zero Rule"},
		{"an empty target", []Rule{OnlyFrom("")}, "rules[0] OnlyFrom: an empty pattern"},
		{"an empty importer", []Rule{OnlyFrom("./secret", "")}, "rules[0] OnlyFrom: an empty pattern"},
		{"never reach with no from", []Rule{OnlyFrom("./secret"), NeverReach("./store")}, "rules[1] NeverReach: no from pattern"},
		{"not from with no importer", []Rule{NotFrom("./secret")}, "rules[0] NotFrom: no importer pattern"},
		{"in dependencies on never reach", []Rule{NeverReach("./store", ".").InDependencies()}, "rules[0] NeverReach: InDependencies applies to OnlyFrom and NotFrom only"},
		{"in dependencies on only imports", []Rule{OnlyImports(".").InDependencies()}, "rules[0] OnlyImports: InDependencies applies to OnlyFrom and NotFrom only"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := check(t.Context(), t.TempDir(), tt.rules, linux)
			if err == nil || err.Error() != tt.want {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestCheckFatal(t *testing.T) {
	rules := []Rule{OnlyFrom("./secret", "./allowed")}
	t.Run("a package that fails to load", func(t *testing.T) {
		root := plant(t)
		write(t, filepath.Join(root, "loadfail", "loadfail.go"), "package loadfail\n\nimport _ \"example.com/planted/missing\"\n")
		_, err := check(t.Context(), root, rules, linux)
		if want := "go list in build 1: package missing does not load; run go list -deps -test ./... in the module, with that build's GOOS and tags and GOWORK=off, to see why"; err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	})
	t.Run("a standard package no Linux build has", func(t *testing.T) {
		root := plant(t)
		write(t, filepath.Join(root, "loadstd", "loadstd.go"), "package loadstd\n\nimport _ \"syscall/js\"\n")
		_, err := check(t.Context(), root, rules, linux)
		if want := "go list in build 1: package syscall/js does not load; run go list -deps -test ./... in the module, with that build's GOOS and tags and GOWORK=off, to see why"; err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	})
	t.Run("a file the walk cannot parse", func(t *testing.T) {
		root := plant(t)
		write(t, filepath.Join(root, "tagged", "broken.go"), "//go:build planted\n\npackage tagged\n\nimport (\n")
		_, err := check(t.Context(), root, rules, linux)
		if want := "tagged/broken.go:5:10: its imports do not parse"; err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	})
	t.Run("no go.mod", func(t *testing.T) {
		_, err := check(t.Context(), t.TempDir(), rules, linux)
		if want := "go.mod cannot be read: file does not exist"; err == nil || err.Error() != want || !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("err = %v, want %q that is fs.ErrNotExist", err, want)
		}
	})
}

// TestCheckFailuresQuoteNoOutsideText runs the public Check over a canary
// planted in each outside text a failure could quote: the parser's, the go
// command's stderr and stdout, a dependency's import path, a rule's
// patterns and an option's GOOS and tags. Where the canary reaches Check
// through the parser's or the go command's stderr, that text is first shown
// to hold it, so the test fails if Check passed it on.
func TestCheckFailuresQuoteNoOutsideText(t *testing.T) {
	const canary = "canary7c41"
	rules := []Rule{OnlyFrom("./secret", "./allowed")}
	t.Run("a parse error quoting the source", func(t *testing.T) {
		root := plant(t)
		src := "//go:build planted\n\npackage tagged\n\nimport \"x\" " + canary + "\n"
		write(t, filepath.Join(root, "tagged", "broken.go"), src)
		if _, err := parser.ParseFile(token.NewFileSet(), "broken.go", src, parser.ImportsOnly); err == nil || !strings.Contains(err.Error(), canary) {
			t.Fatalf("the parser's own error %v does not quote the canary", err)
		}
		t.Chdir(root)
		r := runCheck(t, rules)
		if want := "importrules: tagged/broken.go:5:12: its imports do not parse"; r.fatal != want {
			t.Errorf("fatal = %q, want %q", r.fatal, want)
		}
	})
	t.Run("a parse error under line directives", func(t *testing.T) {
		root := plant(t)
		// The directives name the canary as a file and order the two errors
		// the other way round from the file's own.
		src := "//go:build planted\n\npackage tagged\n\n//line " + canary + ".go:100\nimport _ \"a\\q\"\n//line a.go:1\nimport _ \"b\\q\"\n"
		write(t, filepath.Join(root, "tagged", "broken.go"), src)
		_, err := parser.ParseFile(token.NewFileSet(), "broken.go", src, parser.ImportsOnly)
		if list, _ := errors.AsType[scanner.ErrorList](err); len(list) != 2 || !strings.Contains(list[1].Error(), canary) {
			t.Fatalf("the parser's errors %v are not two, the canary's last", list)
		}
		t.Chdir(root)
		r := runCheck(t, rules)
		if want := "importrules: tagged/broken.go:6:13: its imports do not parse"; r.fatal != want {
			t.Errorf("fatal = %q, want %q", r.fatal, want)
		}
	})
	t.Run("a GOOS that go list refuses on its stderr", func(t *testing.T) {
		root := plant(t)
		assertRawQuotes(t, root, canary, []string{"GOOS=" + canary}, "list", "-e", "-deps", "-test", "-json", "./...")
		t.Chdir(root)
		r := runCheck(t, rules, WithGOOS(canary))
		if want := "importrules: go list in build 2: exit status 2; run the command by hand in the module to see why"; r.fatal != want {
			t.Errorf("fatal = %q, want %q", r.fatal, want)
		}
	})
	t.Run("a go.mod that go refuses on its stderr", func(t *testing.T) {
		root := plant(t)
		write(t, filepath.Join(root, "go.mod"), "module example.com/planted\n\ngo "+canary+"\n")
		assertRawQuotes(t, root, canary, nil, "mod", "edit", "-json")
		t.Chdir(root)
		r := runCheck(t, rules)
		if !strings.HasPrefix(r.fatal, "importrules: go ") || strings.Contains(r.fatal, canary) {
			t.Errorf("fatal = %q, want a go command failure that quotes no go.mod text", r.fatal)
		}
	})
	t.Run("a dependency package that does not load", func(t *testing.T) {
		root := plant(t)
		write(t, filepath.Join(root, "depmiss", "depmiss.go"), "package depmiss\n\nimport _ \"example.com/dep/"+canary+"\"\n")
		t.Chdir(root)
		r := runCheck(t, rules)
		want := "importrules: go list in build 1: a package outside the module does not load; " +
			"run go list -deps -test ./... in the module, with that build's GOOS and tags and GOWORK=off, to see why"
		if r.fatal != want {
			t.Errorf("fatal = %q, want %q", r.fatal, want)
		}
	})
	t.Run("go list output that is not JSON", func(t *testing.T) {
		t.Chdir(plant(t))
		fakeGo(t, canary+" it's {")
		r := runCheck(t, rules)
		if want := "importrules: go list in build 1: its output is not JSON"; r.fatal != want {
			t.Errorf("fatal = %q, want %q", r.fatal, want)
		}
	})
	t.Run("a standard package that does not load", func(t *testing.T) {
		t.Chdir(plant(t))
		fakeGo(t, `{"ImportPath": "syscall/js", "Standard": true, "Error": {"Err": "`+canary+`"}}`)
		r := runCheck(t, rules)
		want := "importrules: go list in build 1: package syscall/js does not load; " +
			"run go list -deps -test ./... in the module, with that build's GOOS and tags and GOWORK=off, to see why"
		if r.fatal != want {
			t.Errorf("fatal = %q, want %q", r.fatal, want)
		}
	})
	t.Run("patterns, tags and a reason", func(t *testing.T) {
		root := plant(t)
		// Only a build with the canary tag has this edge.
		write(t, filepath.Join(root, "tagged", "canary.go"), "//go:build "+canary+"\n\npackage tagged\n\nimport _ \"example.com/planted/walktarget\"\n")
		t.Chdir(root)
		r := runCheck(t, []Rule{OnlyFrom("./secret", "./"+canary).Because("the reason is printed"), NeverReach("./walktarget", "./tagged")}, WithTags(canary))
		want := []string{
			"importrules: allowed imports secret (rules[0] OnlyFrom: the reason is printed)",
			"importrules: rogue imports secret (rules[0] OnlyFrom: the reason is printed)",
			"importrules: rules[0] OnlyFrom: importer pattern 1 matches no package the rule checks",
			"importrules: tagged reaches walktarget (rules[1] NeverReach)",
		}
		if r.fatal != "" || !slices.Equal(r.errors, want) {
			t.Errorf("fatal %q, errors:\n got %q\nwant %q", r.fatal, r.errors, want)
		}
	})
}

// fakeGo puts a go command first on PATH that reports the working
// directory's go.mod for go env, answers {} to go mod edit -json and prints
// list, read from a file beside it, for go list.
func fakeGo(t *testing.T, list string) {
	t.Helper()
	bin := t.TempDir()
	write(t, filepath.Join(bin, "list"), list+"\n")
	write(t, filepath.Join(bin, "go"), "#!/bin/sh\ncase \"$1\" in\nenv) echo \"$(pwd)/go.mod\" ;;\nmod) echo '{}' ;;\n*) while IFS= read -r l; do printf '%s\\n' \"$l\"; done < \"${0%/*}/list\" ;;\nesac\n")
	if err := os.Chmod(filepath.Join(bin, "go"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

// assertRawQuotes fails t unless the go command, run with args in dir,
// fails with a stderr that quotes canary.
func assertRawQuotes(t *testing.T, dir, canary string, env []string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), append([]string{"GOWORK=off"}, env...)...)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), canary) {
		t.Fatalf("go %s: %v, %q: want a failure quoting the canary", strings.Join(args, " "), err, out)
	}
}

// tbRecorder is a testing.TB that keeps what Check reports. Fatalf ends the
// goroutine runCheck starts, as testing.T's does.
type tbRecorder struct {
	testing.TB
	fatal  string
	errors []string
}

func (*tbRecorder) Helper() {}

func (r *tbRecorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *tbRecorder) Fatalf(format string, args ...any) {
	r.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// runCheck runs Check with a recorder and returns it once Check returns or
// fails fatally.
func runCheck(t *testing.T, rules []Rule, opts ...Option) *tbRecorder {
	t.Helper()
	r := &tbRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		Check(r, rules, opts...)
	}()
	<-done
	return r
}

// TestCheckWalkSkips plants an import of a missing package in each
// directory and file `./...` leaves out, which only the walk could reach,
// and behind a build tag in what it keeps, which only the walk reports.
func TestCheckWalkSkips(t *testing.T) {
	root := plant(t)
	const imp = "import _ \"example.com/planted/skiptarget\"\n"
	const tagged = "//go:build planted\n\npackage s\n\n" + imp
	for _, f := range []string{
		".hidden/s.go", "_skip/s.go", "testdata/s.go", "nested/s.go",
		"files/_s.go", "files/.s.go", "deep/vendor/v/s.go",
		"thirdparty/s.go", "any/leaf/s.go",
	} {
		write(t, filepath.Join(root, f), "package s\n\n"+imp)
	}
	write(t, filepath.Join(root, "nested", "go.mod"), "module example.com/nested\n\ngo 1.27\n")
	write(t, filepath.Join(root, "deep", "vendor", "w.go"), tagged)
	write(t, filepath.Join(root, "control.go"), strings.Replace(tagged, "package s", "package planted", 1))
	for _, f := range []string{"sub/thirdparty/s.go", "leafy/s.go", "aleaf/s.go"} {
		write(t, filepath.Join(root, f), tagged)
	}
	f, err := os.OpenFile(filepath.Join(root, "go.mod"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\nignore (\n\t./thirdparty\n\tleaf\n)\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := check(t.Context(), root, []Rule{OnlyFrom("./skiptarget")}, linux)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		". imports skiptarget (rules[0] OnlyFrom)",
		"aleaf imports skiptarget (rules[0] OnlyFrom)",
		"deep/vendor imports skiptarget (rules[0] OnlyFrom)",
		"leafy imports skiptarget (rules[0] OnlyFrom)",
		"sub/thirdparty imports skiptarget (rules[0] OnlyFrom)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("findings:\n got %q\nwant %q", got, want)
	}
}

// TestCheckIgnoredRoot checks the directives that make `./...` match no
// package, by ignoring the module root.
func TestCheckIgnoredRoot(t *testing.T) {
	for name, d := range map[string]string{"dot": ".", "dot slash": "./", "slash": "/", "empty": `""`} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			tagged := "//go:build planted\n\npackage %s\n\nimport _ \"example.com/m/skiptarget\"\n"
			write(t, filepath.Join(root, "go.mod"), "module example.com/m\n\ngo 1.27\n\nignore "+d+"\n")
			write(t, filepath.Join(root, "m.go"), fmt.Sprintf(tagged, "m"))
			write(t, filepath.Join(root, "sub", "s.go"), fmt.Sprintf(tagged, "sub"))
			got, err := check(t.Context(), root, []Rule{OnlyFrom("./skiptarget")}, linux)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 0 {
				t.Errorf("findings = %q, want none", got)
			}
		})
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestModuleRoot(t *testing.T) {
	t.Run("the module of the working directory", func(t *testing.T) {
		root := plant(t)
		t.Chdir(filepath.Join(root, "reach", "a"))
		got, err := moduleRoot(t.Context())
		if err != nil || got != root {
			t.Errorf("moduleRoot(t.Context()) = %q, %v; want %q", got, err, root)
		}
	})
	t.Run("no module", func(t *testing.T) {
		t.Chdir(t.TempDir())
		t.Setenv("GOFLAGS", "")
		t.Setenv("GO111MODULE", "on")
		if _, err := moduleRoot(t.Context()); err == nil || !strings.Contains(err.Error(), "in no module") {
			t.Errorf("err = %v, want no module", err)
		}
	})
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	t.Run("go not on PATH", func(t *testing.T) {
		t.Setenv("PATH", "")
		for _, ctx := range []context.Context{t.Context(), ended} {
			_, err := moduleRoot(ctx)
			if !errors.Is(err, exec.ErrNotFound) || !strings.HasPrefix(err.Error(), "go env GOMOD: ") {
				t.Errorf("err = %v, want go env GOMOD and exec.ErrNotFound", err)
			}
		}
	})
	t.Run("a context that ended before the command", func(t *testing.T) {
		_, err := moduleRoot(ended)
		if !errors.Is(err, context.Canceled) || err.Error() != "go env GOMOD: context canceled" {
			t.Errorf("err = %v, want go env GOMOD: context canceled", err)
		}
	})
	t.Run("a command the context's end kills", func(t *testing.T) {
		bin := t.TempDir()
		started := filepath.Join(bin, "started")
		write(t, filepath.Join(bin, "go"), "#!/bin/sh\n: >\"${0%/*}/started\"\nwhile :; do :; done\n")
		if err := os.Chmod(filepath.Join(bin, "go"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := moduleRoot(ctx)
			done <- err
		}()
		// A cancel before the command starts would take the case above.
		for {
			if _, err := os.Stat(started); err == nil {
				break
			}
			select {
			case err := <-done:
				t.Fatalf("moduleRoot returned %v before the go command started", err)
			case <-time.After(5 * time.Millisecond):
			}
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || err.Error() != "go env GOMOD: context canceled" {
			t.Errorf("err = %v, want go env GOMOD: context canceled", err)
		}
	})
}

func TestCheckPasses(t *testing.T) {
	root := plant(t)
	t.Chdir(root)
	Check(t, []Rule{
		OnlyFrom("./secret", "./allowed", "./rogue"),
		NeverReach("./store", "./tree/...", "./closed/...").Production(),
	}, WithTags("planted"), WithGOOS("darwin", "windows"))
}

func TestOptions(t *testing.T) {
	var got []build
	for _, o := range []Option{WithTags("a", "b"), WithGOOS("darwin", "windows"), {}} {
		got = append(got, o.builds...)
	}
	want := []build{{goos: "linux", tags: []string{"a", "b"}}, {goos: "darwin"}, {goos: "windows"}}
	if !slices.EqualFunc(got, want, func(a, b build) bool { return a.goos == b.goos && slices.Equal(a.tags, b.tags) }) {
		t.Errorf("builds = %v, want %v", got, want)
	}
}
