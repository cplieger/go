package slogx

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// isForm says in which form a line stands, and fails the test where it is none.
func isForm(t *testing.T, line string) Format {
	t.Helper()
	var m map[string]any
	switch {
	case json.Unmarshal([]byte(line), &m) == nil && m["msg"] != nil:
		return JSON
	case strings.HasPrefix(line, "time=") && strings.Contains(line, " msg="):
		return Text
	}
	t.Fatalf("%q is no line of either form", line)
	return JSON
}

// The form changes with the next line, for each logger that was made before, with its
// attributes, its groups, its level and the word for an error's cause.
func TestFormatVar(t *testing.T) {
	var buf bytes.Buffer
	h, level, form := NewHandler(Options{Output: &buf, Format: Text, Cause: func(error) string { return "refused" }})
	made := slog.New(h).With("app", "x").WithGroup("job").With("id", 7)
	for _, tt := range []struct {
		set  Format
		want string
	}{
		{Text, ` level=INFO msg=app.job.done app=x job.id=7 job.n=1 job.error=boom job.cause=refused`},
		{JSON, `"level":"INFO","msg":"app.job.done","app":"x","job":{"id":7,"n":1,"error":"boom","cause":"refused"}}`},
		{Text, ` level=INFO msg=app.job.done app=x job.id=7 job.n=1 job.error=boom job.cause=refused`},
	} {
		form.Set(tt.set)
		if got := form.Format(); got != tt.set {
			t.Errorf("Format = %v, want %v", got, tt.set)
		}
		buf.Reset()
		made.Info("app.job.done", "n", 1, "error", errors.New("boom"))
		if got := strings.TrimSpace(buf.String()); isForm(t, got) != tt.set || !strings.HasSuffix(got, tt.want) {
			t.Errorf("as %v: %q, want it to end with %q", tt.set, got, tt.want)
		}
	}
	level.Set(slog.LevelWarn)
	for _, f := range []Format{JSON, Text} {
		form.Set(f)
		buf.Reset()
		made.Info("app.job.done")
		if buf.Len() != 0 {
			t.Errorf("as %v, a line below the level: %q", f, buf.String())
		}
	}
}

func TestFormatVar_zeroAndInvalid(t *testing.T) {
	var v FormatVar
	if v.Format() != JSON {
		t.Errorf("the zero FormatVar is %v, want json", v.Format())
	}
	defer func() {
		if recover() == nil || v.Format() != JSON {
			t.Errorf("Set of a form that is none did not panic, or left %v", v.Format())
		}
	}()
	v.Set(Format(99))
}

// Setup gives the form of the default logger.
func TestSetup_form(t *testing.T) {
	restoreLoggingDefaults(t)
	var buf bytes.Buffer
	_, form := Setup(Options{Output: &buf})
	slog.Info("app.started")
	form.Set(Text)
	log.Print("app.started") // the log package writes through the same handler
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 || isForm(t, lines[0]) != JSON || isForm(t, lines[1]) != Text {
		t.Errorf("the lines are %q, want one of each form", lines)
	}
}

// While the form changes, every line stays whole.
func TestFormatVar_whileOthersLog(t *testing.T) {
	var buf bytes.Buffer
	h, _, form := NewHandler(Options{Output: &buf})
	made := slog.New(h)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 200 {
				made.Info("app.job.done", "n", i, "text", strings.Repeat("x", 300))
			}
		})
	}
	stop := make(chan struct{})
	var turns sync.WaitGroup
	turns.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				form.Set(Format(i % 2))
			}
		}
	})
	wg.Wait()
	close(stop)
	turns.Wait()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 800 {
		t.Errorf("%d lines, want 800", len(lines))
	}
	seen := map[Format]bool{}
	for _, l := range lines {
		seen[isForm(t, l)] = true
		if strings.Count(l, "x") != 300 {
			t.Fatalf("%q is not whole", l)
		}
	}
	if len(seen) != 2 {
		t.Errorf("only %v was written", seen)
	}
}

// counted says how often it was asked.
type counted struct{ n *int }

func (c counted) LogValue() slog.Value { *c.n++; return slog.IntValue(*c.n) }

// A value of a logger is asked for once, also inside a group, and reads the same in each form.
func TestFormatVar_asksAValueOnce(t *testing.T) {
	var buf bytes.Buffer
	h, _, form := NewHandler(Options{Output: &buf})
	var alone, grouped int
	made := slog.New(h).With("a", counted{&alone}, slog.Group("g", "b", counted{&grouped}))
	for _, f := range []Format{JSON, Text} {
		form.Set(f)
		made.Info("app.job.done")
	}
	if alone != 1 || grouped != 1 || !strings.Contains(buf.String(), `"a":1,"g":{"b":1}`) || !strings.Contains(buf.String(), " a=1 g.b=1") {
		t.Errorf("asked %d and %d times, and the lines are %q", alone, grouped, buf.String())
	}
}
