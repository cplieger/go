package lognames

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLook(t *testing.T) {
	for name, c := range map[string]struct {
		body  string
		want  []string // what each finding has to say
		lines int
	}{
		"names":              {`log.Info("store.export.done", "rows", 5); slog.WarnContext(ctx, "store.export.failed", "error", err); log.LogAttrs(ctx, slog.LevelInfo, "store.opened")`, nil, 3},
		"a sentence":         {`log.Warn("could not export the store", "error", err)`, []string{`4:10: the message "could not export the store" is no name`}, 1},
		"one word":           {`log.Info("started")`, []string{"is no name"}, 1},
		"capitals":           {`log.Info("Store.Export.Failed")`, []string{"is no name"}, 1},
		"a constant":         {`log.Info(started); log.Info(sentence)`, []string{`"it has started" is no name`}, 2},
		"put together":       {`log.Info("store." + event); log.Info(fmt.Sprintf("store.%s", event))`, []string{"put together", "put together"}, 2},
		"a variable":         {`log.InfoContext(ctx, why); log.Warn(why, "n", 1)`, []string{"put together", "put together"}, 2},
		"through a helper":   {`tell("store.export.failed", 1); tell("it failed", 2)`, []string{`"it failed" is no name`}, 2},
		"detail":             {`log.Warn("store.export.failed", "error", err, "detail", "make room on the disk")`, nil, 1},
		"an error as detail": {`log.Warn("store.export.failed", "detail", err.Error()); log.Warn("store.export.failed", "detail", why.Error()); slog.LogAttrs(ctx, slog.LevelWarn, "store.export.failed", slog.String("detail", err.Error()))`, []string{"text of an error", "text of an error", "text of an error"}, 3},
		"constant parts":     {`log.Info("app." + "started"); log.Info(started + ".late"); log.Info("It " + "started")`, []string{`"It started" is no name`}, 3},
		"no log line":        {`http.Error(w, "no", 400); t.Log("x", 1); p.Error(5); p.Info(x); p.Error(x, y)`, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			source := "package x\n\nfunc f() {\n" + c.body + "\n}\n\nconst (\n\tstarted = \"app.started\"\n\tsentence = \"it has started\"\n)\n\nfunc tell(event string, n int) { again(n, event) }\n\nfunc again(n int, event string) { log.Info(event, \"n\", n) }\n"
			if !strings.Contains(c.body, "tell(") {
				source = source[:strings.Index(source, "\nfunc tell")]
			} else {
				c.lines = 1 // the one call of slog
			}
			for file, text := range map[string]string{"xtest/x.go": "package xtest\n\nimport \"testing\"\n\ntype suite struct{ t testing.TB }\n\nfunc (s suite) run() { s.t.Error(\"it is still there\") }\n", "finding.go": "package x\n\nfunc check(f *Finding) { f.Warn(sentence) }\n\nfunc each() { all(func(f *Finding) { f.Warn(\"look at it\") }) }\n", "x.go": source, "x_test.go": "package x\n\nfunc g() { log.Info(\"in a test\") }\n", "testdata/y.go": "package y\n\nfunc g() { log.Info(\"in a sample\") }\n"} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			found, _, lines, err := look(dir)
			if err != nil {
				t.Fatal(err)
			}
			if lines != c.lines {
				t.Errorf("%d log lines, want %d", lines, c.lines)
			}
			if len(found) != len(c.want) {
				t.Fatalf("found %q, want %q", found, c.want)
			}
			for _, want := range c.want {
				if !slices.ContainsFunc(found, func(f string) bool { return strings.Contains(f, want) }) {
					t.Errorf("found %q, want one that says %q", found, want)
				}
			}
		})
	}
}

// The lines of this module's own packages have names too.
func TestCore(t *testing.T) { Check(t, "../..") }

// Nothing to check is no pass: the folder is wrong then.
func TestCheck_noLines(t *testing.T) {
	var quiet recorder
	quiet.TB = t
	Check(&quiet, t.TempDir())
	if quiet.failed != 1 {
		t.Errorf("Check of an empty folder reports %d faults, want 1", quiet.failed)
	}
}

func TestCheck_pages(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("x.go", "package x\n\nfunc f() { log.Info(\"store.opened\"); log.Warn(\"store.export.failed\") }\n")
	opened := write("opened.md", "It logs `store.opened` once.\n")
	table := write("table.md", "| Line | Level |\n|---|---|\n| `store.export.failed` | Warn |\n| `config.yaml` | a file |\n")
	old := write("old.md", "| `store.export.failed` | Warn |\n| `store.export.begun` | Info |\n")
	for name, c := range map[string]struct {
		pages []string
		want  []string
	}{
		"both pages together": {[]string{opened, table}, nil},
		"one is missing":      {[]string{table}, []string{"x.go:3:21: store.opened is not listed in"}},
		"one is gone":         {[]string{opened, old}, []string{"store.export.begun is listed in"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := recorder{TB: t}
			Check(&got, dir, c.pages...)
			if len(got.said) != len(c.want) {
				t.Fatalf("Check says %q, want %q", got.said, c.want)
			}
			for i, want := range c.want {
				if !strings.Contains(got.said[i], want) {
					t.Errorf("Check says %q, want %q", got.said[i], want)
				}
			}
		})
	}
	if _, err := compare(nil, []string{filepath.Join(dir, "none.md")}); err == nil {
		t.Error("a page that is not there: no error")
	}
}

type recorder struct {
	testing.TB
	said   []string
	failed int
}

func (r *recorder) Helper()               {}
func (r *recorder) Error(args ...any)     { r.failed++; r.said = append(r.said, fmt.Sprint(args...)) }
func (r *recorder) Errorf(string, ...any) { r.failed++ }
