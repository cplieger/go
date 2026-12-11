package importrules

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// plant copies the planted modules into a fresh directory, gives each its
// go.mod and points the first at the second, and returns the first's root.
func plant(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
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
	if _, err := f.WriteString("\nreplace example.com/dep => " + filepath.Join(dir, "dep") + "\n"); err != nil {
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
			[]string{"rogue imports secret (OnlyFrom ./allowed)"},
		},
		{
			"reason",
			[]Rule{OnlyFrom("./secret", "./allowed").Because("only allowed holds the secret")},
			linux,
			[]string{"rogue imports secret (OnlyFrom ./allowed: only allowed holds the secret)"},
		},
		{
			"tree target, its own members exempt",
			[]Rule{OnlyFrom("./tree/...", "./allowed")},
			linux,
			[]string{"treeuser imports tree/b (OnlyFrom ./allowed)"},
		},
		{
			"test-only import",
			[]Rule{OnlyFrom("./testtarget")},
			linux,
			[]string{"testonly imports testtarget (OnlyFrom)"},
		},
		{"test-only import under Production", []Rule{OnlyFrom("./testtarget").Production()}, linux, nil},
		{
			"tagged and other-GOOS files caught by the walk",
			[]Rule{OnlyFrom("./walktarget")},
			linux,
			[]string{"goos imports walktarget (OnlyFrom)", "tagged imports walktarget (OnlyFrom)"},
		},
		{
			"two-hop reach names its path",
			[]Rule{NeverReach("./store", "./reach/a")},
			linux,
			[]string{"reach/a reaches store through reach/b (NeverReach)"},
		},
		{"windows-only first edge unseen in the linux build", []Rule{NeverReach("./store", "./winreach/a")}, linux, nil},
		{
			"windows-only first edge in a windows build",
			[]Rule{NeverReach("./store", "./winreach/a")},
			windows,
			[]string{"winreach/a reaches store through winreach/b (NeverReach)"},
		},
		{
			"tagged reach only in a tagged build",
			[]Rule{NeverReach("./walktarget", "./goos", "./tagged")},
			tagged,
			[]string{"tagged reaches walktarget (NeverReach)"},
		},
		{
			"module scope reports only the module's importer",
			[]Rule{OnlyFrom(inner, "./allowed")},
			linux,
			[]string{"depuser imports example.com/dep/inner (OnlyFrom ./allowed)"},
		},
		{
			"in dependencies, a dependency as the importer",
			[]Rule{OnlyFrom(inner, "example.com/dep/gate").InDependencies()},
			linux,
			[]string{
				"depuser imports example.com/dep/inner (OnlyFrom example.com/dep/gate, in dependencies)",
				"example.com/dep/rogue imports example.com/dep/inner (OnlyFrom example.com/dep/gate, in dependencies)",
			},
		},
		{
			"not from",
			[]Rule{NotFrom("./nftarget", "./banned/...")},
			linux,
			[]string{"banned/x imports nftarget (NotFrom ./banned/...)"},
		},
		{
			"only imports, both sides",
			[]Rule{OnlyImports("./closed/...", "./allowedlib")},
			linux,
			[]string{"closed/bad imports other (OnlyImports)", "closed/good imports other (OnlyImports)"},
		},
		{
			"only imports under Production",
			[]Rule{OnlyImports("./closed/...", "./allowedlib").Production()},
			linux,
			[]string{"closed/bad imports other (OnlyImports, production)"},
		},
		{"only imports, every import allowed", []Rule{OnlyImports("./closed/good", "./allowedlib", "./closed/bad").Production()}, linux, nil},
		{
			"external test package and a p_test directory",
			[]Rule{OnlyFrom("./xtarget")},
			linux,
			[]string{"ptest/p_test imports xtarget (OnlyFrom)", "xtest imports xtarget (OnlyFrom)"},
		},
		{
			"external test package under Production",
			[]Rule{OnlyFrom("./xtarget").Production()},
			linux,
			[]string{"ptest/p_test imports xtarget (OnlyFrom, production)"},
		},
		{
			"stale importer",
			[]Rule{OnlyFrom("./secret", "./allowed", "./gone")},
			linux,
			[]string{
				"rogue imports secret (OnlyFrom ./allowed ./gone)",
				"rules[0] (OnlyFrom ./allowed ./gone): pattern ./gone matches no package the rule checks",
			},
		},
		{
			"stale only-imports package",
			[]Rule{OnlyImports("./gone")},
			linux,
			[]string{"rules[0] (OnlyImports): pattern ./gone matches no package the rule checks"},
		},
		{
			"stale from",
			[]Rule{NeverReach("./store", "./gone/...")},
			linux,
			[]string{"rules[0] (NeverReach): pattern ./gone/... matches no package the rule checks"},
		},
		{
			"a dependency is no importer of a module rule",
			[]Rule{OnlyFrom(inner, "example.com/dep/gate")},
			linux,
			[]string{
				"depuser imports example.com/dep/inner (OnlyFrom example.com/dep/gate)",
				"rules[0] (OnlyFrom example.com/dep/gate): pattern example.com/dep/gate matches no package the rule checks",
			},
		},
		{
			"stale in-dependencies importer",
			[]Rule{OnlyFrom("example.com/dep/gate", "example.com/nodep").InDependencies()},
			linux,
			[]string{
				"depuser imports example.com/dep/gate (OnlyFrom example.com/nodep, in dependencies)",
				"rules[0] (OnlyFrom example.com/nodep, in dependencies): pattern example.com/nodep matches no package the rule checks",
			},
		},
		{
			"an in-dependencies importer only the walk sees",
			[]Rule{OnlyFrom("./walktarget", "./tagged").InDependencies()},
			linux,
			[]string{"goos imports walktarget (OnlyFrom ./tagged, in dependencies)"},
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
		if err == nil || !strings.Contains(err.Error(), "package example.com/planted/missing") {
			t.Errorf("err = %v, want a load error naming example.com/planted/missing", err)
		}
	})
	t.Run("a file the walk cannot parse", func(t *testing.T) {
		root := plant(t)
		write(t, filepath.Join(root, "tagged", "broken.go"), "//go:build planted\n\npackage tagged\n\nimport (\n")
		_, err := check(t.Context(), root, rules, linux)
		if err == nil || !strings.Contains(err.Error(), "broken.go") {
			t.Errorf("err = %v, want a parse error naming broken.go", err)
		}
	})
	t.Run("no go.mod", func(t *testing.T) {
		if _, err := check(t.Context(), t.TempDir(), rules, linux); err == nil {
			t.Error("err = nil, want the missing go.mod")
		}
	})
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
		". imports skiptarget (OnlyFrom)",
		"aleaf imports skiptarget (OnlyFrom)",
		"deep/vendor imports skiptarget (OnlyFrom)",
		"leafy imports skiptarget (OnlyFrom)",
		"sub/thirdparty imports skiptarget (OnlyFrom)",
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
	t.Run("go not on PATH", func(t *testing.T) {
		t.Setenv("PATH", "")
		if _, err := moduleRoot(t.Context()); err == nil || !strings.Contains(err.Error(), "go env GOMOD") {
			t.Errorf("err = %v, want the failed go env GOMOD", err)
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
