package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/secretscan/internal/gen"
)

var now = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func rels(tags ...string) []release {
	out := make([]release, len(tags))
	for i, tag := range tags {
		out[i] = release{Tag: tag, Published: now.AddDate(0, 0, -10*(i+1))}
	}
	return out
}

func TestLag(t *testing.T) {
	list := rels("v8.32.0", "v8.31.0", "v8.30.1")
	for _, tc := range []struct {
		name, pinned, ci, want string
	}{
		{"level", "v8.32.0", "v8.32.0", "gitleaks pins: secretscan v8.32.0; newest release v8.32.0 (secretscan matches it); cplieger/ci v8.32.0 (secretscan matches it)"},
		{"one behind is plain", "v8.31.0", "v8.32.0", "gitleaks pins: secretscan v8.31.0; newest release v8.32.0 (secretscan is 1 release behind, for 10 days); cplieger/ci v8.32.0 (secretscan is 1 release behind, for 10 days)"},
		{"two behind warns", "v8.30.1", "v8.31.0", "WARNING: gitleaks pins: secretscan v8.30.1; newest release v8.32.0 (secretscan is 2 releases behind, for 20 days); cplieger/ci v8.31.0 (secretscan is 1 release behind, for 20 days)"},
		{"ahead of ci", "v8.32.0", "v8.30.1", "gitleaks pins: secretscan v8.32.0; newest release v8.32.0 (secretscan matches it); cplieger/ci v8.30.1 (secretscan is 2 releases ahead)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := lag(list, tc.pinned, tc.ci, now)
			if err != nil || got != tc.want {
				t.Errorf("lag = %q, %v\nwant %q", got, err, tc.want)
			}
		})
	}
	t.Run("unknown pin", func(t *testing.T) {
		if _, err := lag(list, "v1.0.0", "v8.32.0", now); err == nil {
			t.Error("lag accepted a pin that is not a release")
		}
	})
}

func TestTitle(t *testing.T) {
	if got := title("v8.30.1", "v8.31.0", []string{"new-rule"}); !strings.HasPrefix(got, "feat(secretscan): ") {
		t.Errorf("title with a new rule %q, want feat", got)
	}
	if got := title("v8.30.1", "v8.31.0", nil); !strings.HasPrefix(got, "fix(secretscan): ") {
		t.Errorf("title with no new rule %q, want fix", got)
	}
}

func TestParseCIPin(t *testing.T) {
	const yaml = "            # renovate: datasource=github-releases depName=gitleaks/gitleaks\n            VERSION=v8.30.1\n"
	if got, err := parseCIPin([]byte(yaml)); err != nil || got != "v8.30.1" {
		t.Errorf("parseCIPin = %q, %v", got, err)
	}
	if _, err := parseCIPin([]byte("VERSION=v8.30.1\n")); err == nil {
		t.Error("parseCIPin read a VERSION with no Renovate comment")
	}
}

func TestChecksum(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	sums := []byte(strings.Repeat("cd", 32) + "  gitleaks_8.30.1_darwin_x64.tar.gz\n" + sum + "  gitleaks_8.30.1_linux_x64.tar.gz\n")
	if got, err := checksum(sums, "gitleaks_8.30.1_linux_x64.tar.gz"); err != nil || got != sum {
		t.Errorf("checksum = %q, %v", got, err)
	}
	if _, err := checksum(sums, "gitleaks_8.30.1_linux_arm64.tar.gz"); err == nil {
		t.Error("checksum found a file the listing does not name")
	}
}

func TestChangedAnswers(t *testing.T) {
	got, err := changedAnswers([]byte(`{"a":"x","b":"","c":"y"}`), []byte(`{"a":"x","b":"z","c":"","d":"w"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []answer{{"b", "", "z"}, {"c", "y", ""}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("changedAnswers = %v, want %v", got, want)
	}
}

// fakeModule writes a module directory holding every generated file.
func fakeModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, path := range generated {
		dest := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, []byte("old "+path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// fakeGo re-records golden.json on the UPDATE_GOLDEN run and returns what
// onParity returns on the other.
func fakeGo(onParity func(stage string, env []string) ([]byte, error)) goFunc {
	return func(_ context.Context, dir string, env []string, _ ...string) ([]byte, error) {
		if slices.Contains(env, "UPDATE_GOLDEN=1") {
			return nil, os.WriteFile(filepath.Join(dir, filepath.FromSlash(goldenFile)), []byte(`{"a":"x"}`), 0o600)
		}
		return onParity(dir, env)
	}
}

// passed is go test -v output in which TestParity ran and passed.
const passed = "=== RUN   TestParity\n--- PASS: TestParity (0.20s)\n    --- PASS: TestParity/true/a (0.01s)\nPASS\nok  \tgithub.com/cplieger/go/secretscan\t0.3s\n"

func TestRegolden(t *testing.T) {
	files := map[string][]byte{rulesFile: []byte("new rules"), pinnedFile: []byte("new pin")}
	cli := gitleaks{path: filepath.Join(t.TempDir(), "gitleaks"), tag: "v8.30.1"}
	pass := func(string, []string) ([]byte, error) { return []byte(passed), nil }
	t.Run("untouched", func(t *testing.T) {
		got, err := regolden(t.Context(), fakeModule(t), files, cli, fakeGo(pass))
		if err != nil || string(got) != `{"a":"x"}` {
			t.Errorf("regolden = %q, %v", got, err)
		}
	})
	t.Run("names the binary and its tag", func(t *testing.T) {
		var got []string
		record := func(_ string, env []string) ([]byte, error) {
			got = env
			return []byte(passed), nil
		}
		if _, err := regolden(t.Context(), fakeModule(t), files, cli, fakeGo(record)); err != nil {
			t.Fatal(err)
		}
		for _, kv := range []string{"SECRETSCAN_GITLEAKS=" + cli.path, "SECRETSCAN_GITLEAKS_VERSION=v8.30.1"} {
			if !slices.Contains(got, kv) {
				t.Errorf("the parity run's environment %q holds no %s", got, kv)
			}
		}
	})
	t.Run("asks for text output", func(t *testing.T) {
		var got []string
		record := func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
			if !slices.Contains(env, "UPDATE_GOLDEN=1") {
				got = args
			}
			return fakeGo(pass)(ctx, dir, env, args...)
		}
		if _, err := regolden(t.Context(), fakeModule(t), files, cli, record); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(got, "-json=false") {
			t.Errorf("the parity run's arguments %q hold no -json=false, so a GOFLAGS=-json hides its PASS line", got)
		}
	})
	for _, path := range generated {
		t.Run("tampered "+strings.ReplaceAll(path, "/", " "), func(t *testing.T) {
			tamper := func(stage string, _ []string) ([]byte, error) {
				return []byte(passed), os.WriteFile(filepath.Join(stage, filepath.FromSlash(path)), []byte("tampered"), 0o600)
			}
			_, err := regolden(t.Context(), fakeModule(t), files, cli, fakeGo(tamper))
			if err == nil || !strings.Contains(err.Error(), path+" changed") {
				t.Errorf("regolden = %v, want a refusal naming %s", err, path)
			}
		})
	}
	t.Run("parity disagrees", func(t *testing.T) {
		disagree := errors.New("disagree")
		_, err := regolden(t.Context(), fakeModule(t), files, cli, fakeGo(func(string, []string) ([]byte, error) { return nil, disagree }))
		if !errors.Is(err, disagree) {
			t.Errorf("regolden = %v, want the parity error", err)
		}
	})
	for _, tc := range []struct{ name, out string }{
		{"parity skipped", "=== RUN   TestParity\n    secretscan_test.go:1: gitleaks is not on PATH\n--- SKIP: TestParity (0.00s)\nPASS\nok  \tgithub.com/cplieger/go/secretscan\t0.1s\n"},
		{"no parity test", "testing: warning: no tests to run\nPASS\nok  \tgithub.com/cplieger/go/secretscan\t0.1s [no tests to run]\n"},
		{"only a subtest passed", "    --- PASS: TestParity/true/a (0.01s)\nPASS\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := func(string, []string) ([]byte, error) { return []byte(tc.out), nil }
			_, err := regolden(t.Context(), fakeModule(t), files, cli, fakeGo(out))
			if err == nil || !strings.Contains(err.Error(), "TestParity did not pass") {
				t.Errorf("regolden = %v, want a refusal saying TestParity did not pass", err)
			}
		})
	}
}

// TestPropose checks that a move refuses a proposal whose files a provider
// rule of the new table matches, and proposes the changed files otherwise.
func TestPropose(t *testing.T) {
	const file = "[[rules]]\nid = \"tok\"\nregex = '''\\b(tok_[A-Z]{12})(?:[\\s;]|$)'''\n"
	tab, err := gen.Parse(gen.Pin{Tag: "v0.0.2", Commit: strings.Repeat("a", 40)}, []byte(file))
	if err != nil {
		t.Fatal(err)
	}
	m := pinMove{before: &tab, after: &tab, from: gen.Pin{Tag: "v0.0.1"}, to: gen.Pin{Tag: "v0.0.2"}}
	old := map[string][]byte{rulesFile: []byte("rules"), pinnedFile: []byte("pin"), goldenFile: []byte("{}")}
	clean := maps.Clone(old)
	clean[rulesFile] = []byte("new rules")
	p, err := m.propose(old, clean)
	if err != nil || !slices.Equal(p.changed, []string{rulesFile}) {
		t.Errorf("propose(clean) changed %q, %v; want %q", p.changed, err, rulesFile)
	}
	for _, path := range generated {
		t.Run(strings.ReplaceAll(path, "/", " "), func(t *testing.T) {
			content := maps.Clone(clean)
			content[path] = []byte(`{"case":"^tok_` + strings.Repeat("Q", 12) + `$"}`)
			if _, err := m.propose(old, content); err == nil || !strings.Contains(err.Error(), path+" holds a string rule tok matches") {
				t.Errorf("propose = %v, want a refusal naming %s", err, path)
			}
		})
	}
}

// TestRateLimit checks the cause get names for a spent unauthenticated rate
// limit, as GitHub's REST docs mark one: a 403 or 429 with
// x-ratelimit-remaining 0 and x-ratelimit-reset in UTC epoch seconds.
func TestRateLimit(t *testing.T) {
	for _, tc := range []struct {
		name, remaining, want string
		status                int
	}{
		{"403 spent", "0", "rate limit is spent; rerun after 2026-12-01T00:00:00Z", http.StatusForbidden},
		{"429 spent", "0", "rate limit is spent; rerun after 2026-12-01T00:00:00Z", http.StatusTooManyRequests},
		{"403 not spent", "12", "", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Ratelimit-Remaining", tc.remaining)
				w.Header().Set("X-Ratelimit-Reset", strconv.FormatInt(now.Unix(), 10))
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			_, err := github{base: srv.URL}.get(t.Context(), srv.URL+"/x", "application/vnd.github+json", 1<<10)
			if err == nil {
				t.Fatal("get accepted an error status")
			}
			if limited := strings.Contains(err.Error(), "rate limit"); limited != (tc.want != "") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("get = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestGoEnv(t *testing.T) {
	environ := []string{"HOME=/home/u", "CI=true", "GITHUB_TOKEN=t1", "GH_TOKEN=t2", "GITHUB_TOKENS=kept", "PATH=/bin"}
	got := goEnv(environ, []string{"GOWORK=off"})
	want := []string{"HOME=/home/u", "GITHUB_TOKENS=kept", "PATH=/bin", "GOWORK=off"}
	if !slices.Equal(got, want) {
		t.Errorf("goEnv = %q, want %q", got, want)
	}
}

// TestGoCommand runs goCommand with a stand-in go that writes its
// environment to a file in its working directory.
func TestGoCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nenv > env.out\necho stdout\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GITHUB_TOKEN", "go-command-test-token")
	t.Setenv("GH_TOKEN", "go-command-test-token")
	t.Setenv("CI", "true")
	dir := t.TempDir()
	stdout, err := goCommand(t.Context(), dir, []string{"GOWORK=off"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if string(stdout) != "stdout\n" {
		t.Errorf("goCommand returned %q, want go's standard output", stdout)
	}
	out, err := os.ReadFile(filepath.Join(dir, "env.out"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(out)) {
		if k, _, _ := strings.Cut(line, "="); k == "GITHUB_TOKEN" || k == "GH_TOKEN" || k == "CI" {
			t.Errorf("go inherited %s", k)
		}
	}
	if !strings.Contains(string(out), "GOWORK=off\n") {
		t.Errorf("go did not get GOWORK=off:\n%s", out)
	}
}
