package alertrules_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// recorder is a testing.TB that keeps what a check reports. Fatalf ends the
// goroutine run starts, as testing.T's does.
type recorder struct {
	testing.TB
	fatal  string
	errors []string
	mu     sync.Mutex
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.mu.Lock()
	r.fatal = fmt.Sprintf(format, args...)
	r.mu.Unlock()
	runtime.Goexit()
}

// run calls check with a recorder and returns it once check returns or
// fails fatally.
func run(t *testing.T, check func(testing.TB)) *recorder {
	t.Helper()
	r := &recorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		check(r)
	}()
	<-done
	return r
}

// writeFiles writes each name's content into a fresh directory.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// alertRule is one alerting rule of a planted file.
type alertRule struct {
	name, expr string
}

// ruleYAML renders rules as one group named app.
func ruleYAML(rules []alertRule) string {
	var b strings.Builder
	b.WriteString("groups:\n  - name: app\n    rules:\n")
	for _, r := range rules {
		fmt.Fprintf(&b, "      - alert: %s\n        expr: %q\n        for: 5m\n        labels:\n          severity: warning\n", r.name, r.expr)
	}
	return b.String()
}

func report(t *testing.T, r *recorder, want []string) {
	t.Helper()
	if r.fatal != "" {
		t.Fatalf("fatal: %s", r.fatal)
	}
	if !slices.Equal(r.errors, want) {
		t.Errorf("findings:\n got %q\nwant %q", r.errors, want)
	}
}
