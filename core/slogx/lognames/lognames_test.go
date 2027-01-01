package lognames

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	noName  = "is no name like"
	runtime = "put together while the program runs"
	inError = "detail is the text of an error"
)

// write makes the files below a new folder.
func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for file, text := range files {
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLook(t *testing.T) {
	for name, c := range map[string]struct {
		code  string   // the declarations of the package
		want  []string // what each finding has to say, in the order of the lines
		lines int
	}{
		"names":          {`func f() { log.Info("store.export.done", "rows", 5); slog.WarnContext(ctx, "store.export.failed", "error", err); log.LogAttrs(ctx, slog.LevelInfo, "store.opened") }`, nil, 3},
		"a sentence":     {`func f() { log.Warn("could not export the store", "error", err) }`, []string{`x.go:3:21: the message "could not export the store" is no name`}, 1},
		"one word":       {`func f() { log.Info("started") }`, []string{noName}, 1},
		"capitals":       {`func f() { log.Info("Store.Export.Failed") }`, []string{noName}, 1},
		"put together":   {`func f() { log.Info("store." + event); log.Info(fmt.Sprintf("store.%s", event)); log.Info(err.Error()); log.Warn(e.name, "n", 1) }`, []string{runtime, runtime, runtime, runtime}, 4},
		"a variable":     {`func f() { log.InfoContext(ctx, why); log.Warn(why) }`, []string{runtime, runtime}, 2},
		"constants":      {"const area = \"app.\"\nconst started = area + \"started\"\nfunc f() { const late = \"it is late\"; log.Info(started); log.Info(area + \"stopped\"); log.Info(late); log.Info((\"app.\") + (\"ready\")) }", []string{`"it is late" is no name`}, 4},
		"one that hides": {"const name = name\nfunc f() { log.Info(name) }", []string{runtime}, 1},

		"a logger by its type":  {"type s struct{ out *slog.Logger; toasts *Toaster; log *journal }\nfunc (s *s) f(l *slog.Logger, w *Writer) { l.Info(\"it began\"); s.out.Info(\"it began\"); s.toasts.Error(\"could not save\"); s.log.Info(\"x\"); w.Warn(code) }", []string{noName, noName}, 2},
		"a logger by its name":  {`func f() { c.logger.Info("a"); orDefault(p.log).Info("b"); s.auditLog.Info("c"); slog.Default().With("x", 1).Info("d") }`, []string{noName, noName, noName, noName}, 4},
		"another by its form":   {`func f() { out.Info("it began", "n", 1); out.InfoContext(ctx, "it began") }`, []string{noName, noName}, 2},
		"no logger":             {`func f() { http.Error(w, "no", 400); respond.Error(w, "x"); respond.Error("no such page", 404); t.Log("x", 1); p.Error(5); p.Info(x); catalog.Error("no such thing"); dialog.Warn("sure?") }`, nil, 0},
		"a parameter no logger": {`func f(log *Finding) { log.Warn("look at it"); all(func(f *Finding) { f.Warn(code, "x") }) }`, nil, 0},

		"through a function":              {"func f() { tell(\"store.export.failed\", 1); tell(\"it failed\", 2); tell(why, 3) }\nfunc tell(event string, n int) { again(n, event) }\nfunc again(n int, event string) { log.Info(event, \"n\", n) }", []string{`"it failed" is no name`, runtime}, 1},
		"through a method":                {"type events struct{}\ntype s struct{ events *events }\nfunc (e *events) Add(event string) { log.Info(event) }\nfunc (s *s) f(e *events) { s.events.Add(\"it began\"); e.Add(why); wg.Add(1); form.Add(\"a b\", \"c\"); (&list{}).Add(\"x\") }", []string{noName, runtime}, 1},
		"through a variable":              {"type once struct{}\nvar first once\nfunc (o *once) warn(event string) { o.do(func() { log.Warn(event) }) }\nfunc f() { first.warn(\"it began\"); second := &once{}; second.warn(\"it went on\") }", []string{`"it began"`, `"it went on"`}, 1},
		"through a closure":               {"func f() { tell := func(event string) { log.Info(event) }; tell(\"it began\"); tell(\"app.began\") }", []string{`"it began"`}, 1},
		"through a field":                 {"func f() { c.tell = func(event string, n int) { log.Info(event) }; x.tell(\"it began\", 1); x.tell(n, 2) }\nfunc g(n int) { x.tell(n, 3) }\nfunc h() { g(4) }", []string{`"it began"`}, 1},
		"through a lower case method":     {"func f() { c := settings(); c.fallback(\"it is off\", 1) }\nfunc (c *config) fallback(event string, n int) { log.Info(event, \"n\", n) }", []string{`"it is off"`}, 1},
		"a method of two types":           {"func f() { c := settings(); c.fallback(\"it is off\") }\nfunc (c *config) fallback(event string) { log.Info(event) }\nfunc (c *other) fallback(event string) {}", nil, 1},
		"a type of its own":               {"type kind string\nconst late kind = \"it is late\"\nfunc f() { tell(late); tell(kind(why)) }\nfunc tell(k kind) { log.Info(string(k)) }", []string{`"it is late"`, runtime}, 1},
		"out of a table":                  {"type warning struct { msg string; n int }\nfunc f() { for _, w := range all { log.Warn(w.msg, \"n\", w.n) } }\nvar all = []warning{{msg: \"store.opened\"}, {msg: \"it is late\"}}\nvar by = map[string]*warning{\"a\": {n: 1, msg: \"it is early\"}}\nfunc g(w *warning) *warning { w.msg = \"it is new\"; return &warning{msg: \"it is old\"} }", []string{`"it is late"`, `"it is early"`, `"it is new"`, `"it is old"`}, 1},
		"a table without names of fields": {"type warning struct { msg string; n int }\nfunc f(w warning) { log.Warn(w.msg) }\nvar one = warning{\"store.opened\", 1}\nvar none = warning{}", []string{"name the fields of this warning"}, 1},
		"a table through a helper":        {"type warning struct { msg string }\nfunc f(w warning) { log.Warn(w.msg) }\nfunc warn(event string) warning { return warning{msg: event} }\nvar one = warn(\"it is late\")", []string{`"it is late"`}, 1},
		"one of two tables":               {"type warning struct { msg string }\ntype failure struct { msg string }\nfunc f(w warning) { log.Warn(w.msg); log.Warn(x.msg) }\nvar one, two = warning{msg: \"it is late\"}, failure{msg: \"no\"}", []string{runtime, `"it is late"`}, 2},
		"a line that comes often":         {"type s struct{ warns *slogx.Limited }\nfunc (s *s) f() { s.warns.Log(ctx, log, level, \"a key\", \"it failed\", \"n\", 1); s.warns.Log(ctx, nil, level, key, \"store.export.failed\") }\nvar seldom = slogx.NewLimited(1, 2)\nfunc g() { seldom.Log(ctx, nil, level, key, \"it is off\", \"detail\", err.Error()); seldom.Now(1, 2, 3, 4, \"of day\") }", []string{`"it failed"`, `"it is off"`, inError}, 3},
		"behind a local name":             {"type keys struct{ warn *slogx.Limited; out *slog.Logger; all []string }\ntype s struct{ keys *keys }\nfunc (s *s) f() { v := s.keys; v.warn.Log(ctx, log, level, \"a key\", \"it failed\")\nw := s.keys.warn; w.Log(ctx, log, level, \"a key\", \"it is off\")\no := v.out; o.Info(\"it began\")\nn := v.all; n.Info(\"no line\") }", []string{`"it failed"`, `"it is off"`, `"it began"`}, 3},
		"such a line through a helper":    {"type s struct{ warns *slogx.Limited }\nfunc (s *s) sometimes(ctx context.Context, level slog.Level, msg string, args ...any) { s.warns.Log(ctx, s.log, level, msg, msg, args...) }\nfunc (s *s) f() { s.sometimes(ctx, 1, \"it is late\", \"n\", 2); s.sometimes(ctx, 1, why); s.sometimes(ctx, 1, \"store.opened\") }", []string{`"it is late"`, runtime}, 1},
		"through an embedded method":      {"type a struct{ base }\nfunc (b base) warn(msg string, args ...any) { log.Warn(msg, args...) }\nfunc (x *a) f() { x.warn(\"it is late\"); x.base.warn(\"it is off\", \"n\", 1); x.warn(\"store.opened\") }", []string{`"it is late"`, `"it is off"`}, 1},
		"embedded in what is embedded":    {"type a struct{ *b }\ntype b struct{ *a; base }\nfunc (b *base) warn(msg string) { log.Warn(msg) }\nfunc (x a) f() { x.warn(\"it is late\") }\nfunc (c *base) g(x *b) { x.warn(\"it is off\"); x.none(\"no line\") }", []string{`"it is late"`, `"it is off"`}, 1},
		"an embedded method that hides":   {"type a struct{ base }\ntype c struct{ base; warn func(string) }\nfunc (b base) warn(msg string) { log.Warn(msg) }\nfunc (x a) warn(text string) { show(text) }\nfunc (x a) f(y c) { x.warn(\"sure?\"); y.warn(\"sure?\"); x.base.warn(\"it is late\") }", []string{`"it is late"`}, 1},
		"embedded in a type named a log":  {"type auditLog struct{ base }\nfunc (b base) warn(msg string) { log.Warn(msg) }\nfunc f(x *auditLog) { x.warn(\"it is late\") }", []string{`"it is late"`}, 1},
		"an embedded logger":              {"type a struct{ *slog.Logger }\ntype c struct{ *slog.Logger }\nfunc (x *a) f(y *c) { x.Info(\"it began\"); x.Logger.Warn(\"it is late\"); y.Info(\"sure?\") }\nfunc (c *c) Info(text string) { show(text) }", []string{`"it began"`, `"it is late"`}, 2},
		"an embedded limited logger":      {"type a struct{ *slogx.Limited }\ntype auditLog struct{ *slogx.Limited }\nfunc (x *a) f(y *auditLog) { x.Log(ctx, log, level, \"a key\", \"it failed\"); y.Log(ctx, log, level, key, \"store.opened\") }", []string{`"it failed"`}, 2},
		"embedded beside a logger":        {"type a struct{ *slogx.Limited; *slog.Logger; base }\nfunc (b base) warn(msg string) { log.Warn(msg) }\nfunc (x a) f() { x.Info(\"it began\"); x.InfoContext(ctx, \"it went on\"); x.warn(\"it is late\") }", []string{`"it began"`, `"it went on"`, `"it is late"`}, 3},
		"embedded under its own name":     {"type Logger struct{ *slog.Logger }\ntype a struct{ *Logger }\nfunc (x *a) f() { x.Info(\"it began\") }", []string{`"it began"`}, 1},
		"a log with an embedded method":   {"type auditLog struct{ sink }\nfunc (s sink) Info(msg string) { s.write(msg) }\nfunc f(x *auditLog) { x.Info(\"it began\") }", []string{`"it began"`}, 1},
		"a type of a function as well":    {"type a struct{ base }\nfunc (b base) warn(msg string) { log.Warn(msg) }\nfunc (x *a) f() { x.warn(\"it is late\") }\nfunc g() { type a struct{ n int } }", []string{`"it is late"`}, 1},
		"a field of what is embedded":     {"type a struct{ base }\ntype base struct{ out *slog.Logger }\ntype c struct{ out *Writer }\nfunc (x *a) f(c *c) { x.out.Info(\"it began\"); c.out.Info(\"it began\") }", []string{`"it began"`}, 1},
		"a table in what is embedded":     {"type warning struct{ base; n int }\ntype base struct{ msg string }\ntype other struct{ msg string }\nfunc f(w warning) { log.Warn(w.msg) }\nvar one, two = warning{base: base{msg: \"it is late\"}}, other{msg: \"no\"}", []string{`"it is late"`}, 1},
		"of no name":                      {`func f() { all(func(event string) { log.Info(event) }) }`, []string{runtime}, 1},
		"a name of its own":               {"func f(event string) { log.Info(\"app.began\", \"event\", event) }\nfunc g() { f(\"it began\") }", nil, 1},
		"detail":                          {`func f() { log.Warn("store.export.failed", "error", err, "detail", "make room on the disk"); log.Warn("store.export.failed", "detail", adviceFor(err)) }`, nil, 2},
		"an error as detail":              {`func f() { log.Warn("a.b", "detail", err.Error()); log.Warn("a.b", "detail", readErr); log.Warn("a.b", "detail", fmt.Sprint("no: ", err)); log.Warn("a.b", "detail", clean(why.Error())); log.LogAttrs(ctx, 1, "a.b", slog.String("detail", err.Error())) }`, []string{inError, inError, inError, inError, inError}, 5},
		"a helper's detail":               {"func f() { tell(\"a.b\", \"detail\", err.Error()) }\nfunc tell(event string, args ...any) { log.Info(event, args...) }", []string{inError}, 1},
		"a kit for tests":                 {"import \"testing\"\ntype s struct{ t testing.TB }\nfunc (s s) f() { s.t.Error(\"it is still there\", \"id\", 1) }", nil, 0},
		"a detail by a constant":          {"const key = \"detail\"\nfunc f() { log.Warn(\"a.b\", key, err.Error()) }", []string{inError}, 1},
		"two fields of one name":          {"type a struct{ out *slog.Logger }\ntype b struct{ out *Writer }\nfunc (a a) f(b *b) { a.out.Info(\"it began\"); b.out.Info(\"it began\"); c.out.Info(\"who knows\") }", []string{noName}, 1},
		"a constant of a function hides":  {"const event = \"store.opened\"\nfunc f() { const event = \"it is open\"; log.Info(event); func() { log.Info(event) }() }\nfunc g() { log.Info(event) }", []string{`"it is open"`, `"it is open"`}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			line := "package x\n\n" + c.code + "\n"
			p, err := look(write(t, map[string]string{
				"x.go":                line,
				"x_test.go":           "package x\n\nfunc g() { log.Info(\"in a test\") }\n",
				"testdata/y.go":       "package y\n\nfunc g() { log.Info(\"in a sample\") }\n",
				"vendor/z/z.go":       "package z\n\nfunc g() { log.Info(\"of somebody else\") }\n",
				".hidden/h.go":        "package h\n\nfunc g() { log.Info(\"hidden\") }\n",
				"node_modules/n/n.go": "package n\n\nfunc g() { log.Info(\"of a module\") }\n",
			}))
			if err != nil {
				t.Fatal(err)
			}
			if p.lines != c.lines {
				t.Errorf("%d log lines, want %d", p.lines, c.lines)
			}
			if len(p.found) != len(c.want) {
				t.Fatalf("found %q, want %q", p.found, c.want)
			}
			for i, want := range c.want {
				if !strings.Contains(p.found[i], want) {
					t.Errorf("found %q, want %q", p.found[i], want)
				}
			}
		})
	}
}

// A name can come out of another package of the program.
func TestLook_constantOfAnotherPackage(t *testing.T) {
	p, err := look(write(t, map[string]string{
		"events/events.go": "package events\n\nconst Failed = \"store.export.failed\"\nconst Began = \"it began\"\n",
		"app/app.go":       "package app\n\nfunc f() { log.Warn(events.Failed, \"error\", err); log.Info(events.Began); log.Info(other.Name) }\n",
		"web/web.go":       "package web\n\nimport ev \"example.org/app/events\"\n\nfunc f() { log.Info(ev.Failed) }\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.found) != 2 || !strings.Contains(p.found[0], `"it began" is no name`) || !strings.Contains(p.found[1], runtime) {
		t.Errorf("found %q, want the sentence and the name that nobody can look up", p.found)
	}
	if p.names["store.export.failed"] == "" {
		t.Errorf("names %v, want the one of events", p.names)
	}
}

func TestLook_typeOfTheSameNameElsewhere(t *testing.T) {
	p, err := look(write(t, map[string]string{
		"app/app.go": "package app\n\ntype event struct{ base }\ntype base struct{ msg string; out *slog.Logger }\n\nvar late = base{msg: \"it is late\"}\n\nfunc f(e event) { e.out.Info(\"it began\"); log.Info(e.msg) }\n",
		"web/web.go": "package web\n\ntype event struct{ msg string; out *Writer }\n\nvar shown = event{msg: \"for the page\"}\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(p.found, "\n"); len(p.found) != 2 || !strings.Contains(got, `"it is late"`) || !strings.Contains(got, `"it began"`) {
		t.Errorf("found %q, want the two sentences of app", p.found)
	}
}

func TestLook_brokenSource(t *testing.T) {
	if _, err := look(write(t, map[string]string{"x.go": "package x\nfunc {"})); err == nil {
		t.Error("look of a file that is no Go: no error")
	}
	if _, err := look(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("look of a folder that is not there: no error")
	}
}

// The lines of this module's own packages have names too.
func TestCore(t *testing.T) { Check(t, "../..") }

// Nothing to check is no pass: the folder is wrong then.
func TestCheck_noLines(t *testing.T) {
	quiet := recorder{TB: t}
	Check(&quiet, t.TempDir())
	if len(quiet.said) != 1 || !strings.Contains(quiet.said[0], "nothing was checked") {
		t.Errorf("Check of an empty folder says %q, want that nothing was checked", quiet.said)
	}
}

func TestCheck_pages(t *testing.T) {
	dir := write(t, map[string]string{
		"x.go":      "package x\n\nfunc f() { log.Info(\"store.opened\"); log.Warn(\"store.export.failed\") }\n",
		"opened.md": "It logs `store.opened` once.\n",
		"table.md":  "| Line | Level |\n|---|---|\n| `store.export.failed` | Warn |\n| `config.yaml` | a file |\n",
		"old.md":    "| `store.export.failed` | Warn |\n| `store.export.begun` | Info |\n",
	})
	page := func(names ...string) (pages []string) {
		for _, n := range names {
			pages = append(pages, filepath.Join(dir, n))
		}
		return pages
	}
	for name, c := range map[string]struct {
		pages []string
		want  []string
	}{
		"both pages together": {page("opened.md", "table.md"), nil},
		"one is missing":      {page("table.md"), []string{"x.go:3:21: store.opened is not listed in"}},
		"one is gone":         {page("opened.md", "old.md"), []string{"store.export.begun is listed in"}},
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
	if _, err := compare(nil, page("none.md")); err == nil {
		t.Error("a page that is not there: no error")
	}
}

type recorder struct {
	testing.TB
	said []string
}

func (*recorder) Helper()             {}
func (r *recorder) Error(args ...any) { r.said = append(r.said, fmt.Sprint(args...)) }
func (r *recorder) Errorf(format string, a ...any) {
	r.said = append(r.said, fmt.Sprintf(format, a...))
}
