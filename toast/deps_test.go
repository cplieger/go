package toast_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cplieger/go/apptest/importrules"
)

// engine is the root package and every internal package: toast's own
// domain, which an app links whether or not it serves toast's rows.
var engine = []string{".", "./internal/..."}

// importRules are the module's import rules. Each counts test files too, so
// no engine test reaches for an HTTP or access type either.
func importRules() []importrules.Rule {
	rules := make([]importrules.Rule, 0, 9)
	for _, m := range []string{
		"github.com/cplieger/go/httpwire/...",
		"github.com/cplieger/go/httpserver/...",
		"github.com/cplieger/go/sse/...",
		"github.com/cplieger/access/...",
	} {
		rules = append(rules, importrules.NotFrom(m, engine...).
			Because("the engine serves no HTTP and reads no access type; toasthttp and toastaccess do"))
	}
	return append(rules,
		importrules.OnlyFrom("./toasthttp/...", "./toasttest/...").
			Because("only the harness builds on the rows; the follower never does"),
		importrules.OnlyFrom("./toastaccess/...", "./toasthttp/...", "./toasttest/...").
			Because("only the adapters and the harness build on the follower"),
		importrules.OnlyFrom("github.com/cplieger/go/wiregen/...").
			Because("the TypeScript generator is a build tool, never linked into an app"),
		importrules.NotFrom("github.com/cplieger/bolttable/boltwire/...", engine...).
			Because("the engine takes bolttable's tables, never its HTTP rows"),
		importrules.NotFrom("github.com/cplieger/bolttable/v2/boltwire/...", engine...).
			Because("the engine takes bolttable's tables, never its HTTP rows"),
	)
}

func TestImportRules(t *testing.T) {
	importrules.Check(t, importRules())
}

// recorder is a testing.TB that keeps what importrules.Check reports, so a
// fixture's violations are the test's data and not its failure.
type recorder struct {
	testing.TB
	fatal  string
	errors []string
}

func (*recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// Fatalf stops the goroutine as testing.T's does, since Check reads on
// after a Fatalf it expects never to return.
func (r *recorder) Fatalf(format string, args ...any) {
	r.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// plantGate builds the fixture module for one case: testdata/importgate's
// skeleton with the files of cases/<name> on top, none for "", beside the
// stub modules its go.mod replaces. The go.mod files are stored as
// go.mod.planted, since a directory holding a go.mod is left out of the
// module's zip.
func plantGate(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "toast")
	gate := filepath.Join("testdata", "importgate")
	for _, c := range []struct{ from, to string }{
		{filepath.Join(gate, "base"), root},
		{filepath.Join(gate, "stubs"), filepath.Join(dir, "stubs")},
	} {
		if err := os.CopyFS(c.to, os.DirFS(c.from)); err != nil {
			t.Fatal(err)
		}
	}
	if name != "" {
		if err := os.CopyFS(root, os.DirFS(filepath.Join(gate, "cases", name))); err != nil {
			t.Fatal(err)
		}
	}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != "go.mod.planted" {
			return err
		}
		return os.Rename(path, filepath.Join(filepath.Dir(path), "go.mod"))
	})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestImportGateFindsViolations(t *testing.T) {
	tests := []struct {
		name string
		want []string // each finding's start, with its rule's number
	}{
		{"", nil},
		{"engine_httpwire", []string{"importrules: internal/ledger imports a package outside the module (rules[0]"}},
		{"engine_httpserver", []string{"importrules: . imports a package outside the module (rules[1]"}},
		{"engine_test_sse", []string{"importrules: internal/store imports a package outside the module (rules[2]"}},
		{"engine_access", []string{"importrules: . imports a package outside the module (rules[3]"}},
		{"engine_toasthttp", []string{"importrules: internal/store imports toasthttp (rules[4]"}},
		{"engine_toastaccess", []string{"importrules: . imports toastaccess (rules[5]"}},
		{"toastaccess_toasthttp", []string{"importrules: toastaccess imports toasthttp (rules[4]"}},
		{"wiregen", []string{"importrules: toasthttp imports a package outside the module (rules[6]"}},
		{"engine_boltwire", []string{"importrules: internal/ledger imports a package outside the module (rules[7]"}},
		{"engine_v2_boltwire", []string{"importrules: internal/store imports a package outside the module (rules[8]"}},
	}
	for _, tt := range tests {
		t.Run("case="+tt.name, func(t *testing.T) {
			t.Chdir(plantGate(t, tt.name))
			r := &recorder{TB: t}
			done := make(chan struct{})
			go func() {
				defer close(done)
				importrules.Check(r, importRules())
			}()
			<-done
			if r.fatal != "" {
				t.Fatalf("Check stopped: %s", r.fatal)
			}
			if len(r.errors) != len(tt.want) {
				t.Fatalf("Check reported %q, want %d findings starting %q", r.errors, len(tt.want), tt.want)
			}
			for i, w := range tt.want {
				if !strings.HasPrefix(r.errors[i], w+" ") {
					t.Errorf("finding %d = %q, want it to start %q", i, r.errors[i], w)
				}
			}
		})
	}
}
