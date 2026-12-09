package secretscan

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
)

const (
	goldenFile = "testdata/golden.json"
	regen      = "re-record with go generate -run TestGolden ."
)

// extraCases cover the match order and the per-match checks; like the true
// cases they are assembled at test time.
func extraCases() map[string]string {
	pat := assemble([]part{lit("ghp_"), gen(36, "0-9A-Za-z")})
	lab := assemble([]part{lit("glpat-"), gen(20, "0-9A-Za-z")})
	return map[string]string{
		"order/specific-before-generic": `api_key = "` + pat + `"`,
		"order/file-order":              lab + " " + pat,
		"entropy/second-match":          "glpat-" + strings.Repeat("a", 20) + " " + lab,
		"inline-allow-ignored":          pat + " // gitleaks:allow",
	}
}

// cases returns every recorded case by name: true/<rule>, extra cases, and
// corpus/<file> for each false case in testdata/corpus.
func cases(t testing.TB) map[string]string {
	t.Helper()
	out := extraCases()
	for _, c := range trueCases {
		out["true/"+c.rule] = assemble(c.parts)
	}
	files, err := filepath.Glob("testdata/corpus/*.txt")
	if err != nil || len(files) == 0 {
		t.Fatalf("no corpus files: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out["corpus/"+strings.TrimSuffix(filepath.Base(f), ".txt")] = string(b)
	}
	return out
}

func readGolden(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatalf("read %s: %v; %s", goldenFile, err, regen)
	}
	var g map[string]string
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatalf("%s: %v", goldenFile, err)
	}
	return g
}

// TestGolden compares each case's answer with testdata/golden.json, where ""
// is no match. With UPDATE_GOLDEN=1 it records them instead, never under CI,
// so a stale file fails there rather than being rewritten.
func TestGolden(t *testing.T) {
	got := make(map[string]string)
	for name, s := range cases(t) {
		rule, ok := Match(s)
		if ok != (rule != "") {
			t.Errorf("%s: Match returned (%q, %v)", name, rule, ok)
		}
		got[name] = rule
	}
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if os.Getenv("CI") != "" {
			t.Fatal("UPDATE_GOLDEN is refused under CI")
		}
		b, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenFile, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want := readGolden(t)
	for _, name := range slices.Sorted(maps.Keys(got)) {
		w, ok := want[name]
		if !ok {
			t.Errorf("%s has no recorded answer; %s", name, regen)
			continue
		}
		if got[name] != w {
			t.Errorf("%s: Match answers %q, recorded %q; %s", name, got[name], w, regen)
		}
	}
	for name := range want {
		if _, ok := got[name]; !ok {
			t.Errorf("%s is recorded but is no longer a case; %s", name, regen)
		}
	}
}

func TestRecordedOrder(t *testing.T) {
	want := map[string]string{
		"order/specific-before-generic": "github-pat",
		"order/file-order":              "github-pat",
		"entropy/second-match":          "gitlab-pat",
		"inline-allow-ignored":          "github-pat",
	}
	g := readGolden(t)
	for name, rule := range want {
		if g[name] != rule {
			t.Errorf("%s is recorded as %q, want %q", name, g[name], rule)
		}
	}
	for name, rule := range g {
		if strings.HasPrefix(name, "corpus/") && rule != "" {
			t.Errorf("false case %s is recorded as %q", name, rule)
		}
	}
}

// TestTrueCasesComplete holds trueCases to one case per rule, each matched by
// its own rule whatever an earlier rule answers first.
func TestTrueCasesComplete(t *testing.T) {
	seen := make(map[string]bool)
	for _, c := range trueCases {
		if seen[c.rule] {
			t.Errorf("%s has two true cases", c.rule)
		}
		seen[c.rule] = true
	}
	tab := table()
	for i := range tab.rules {
		r := &tab.rules[i]
		if !seen[r.id] {
			t.Errorf("rule %s has no true case in cases_test.go", r.id)
			continue
		}
		delete(seen, r.id)
		i := slices.IndexFunc(trueCases, func(c trueCase) bool { return c.rule == r.id })
		s := assemble(trueCases[i].parts)
		if !r.runs(strings.ToLower(s)) || !tab.matches(r, s) {
			t.Errorf("true case for %s is not matched by its rule", r.id)
		}
	}
	for id := range seen {
		t.Errorf("true case for %s names no rule", id)
	}
}

func TestMaxInput(t *testing.T) {
	tok := assemble([]part{lit("ghp_"), gen(36, "0-9A-Za-z")})
	inside := strings.Repeat(" ", MaxInput-len(tok)) + tok
	if rule, ok := Match(inside); !ok || rule != "github-pat" {
		t.Errorf("a token ending at MaxInput: Match = (%q, %v), want github-pat", rule, ok)
	}
	if rule, ok := Match(strings.Repeat(" ", MaxInput) + tok); ok {
		t.Errorf("a token starting at MaxInput: Match = %q, want no match", rule)
	}
	if rule, ok := Match(" " + inside); ok {
		t.Errorf("a token cut by MaxInput: Match = %q, want no match", rule)
	}
}

func FuzzMatch(f *testing.F) {
	for _, s := range cases(f) {
		f.Add(s)
	}
	ids := make(map[string]bool, len(rules))
	for _, r := range rules {
		ids[r.id] = true
	}
	f.Fuzz(func(t *testing.T, s string) {
		rule, ok := Match(s)
		if ok != ids[rule] {
			t.Fatalf("Match returned (%q, %v)", rule, ok)
		}
		if len(s) > MaxInput {
			if head, _ := Match(s[:MaxInput]); head != rule {
				t.Fatalf("Match answers %q, and %q on the first MaxInput bytes", rule, head)
			}
		}
	})
}

// The refresh names the gitleaks binary TestParity runs, and the release tag
// it must report, in these variables.
const (
	gitleaksEnv        = "SECRETSCAN_GITLEAKS"
	gitleaksVersionEnv = "SECRETSCAN_GITLEAKS_VERSION"
)

// pinLine is the version record of rules_gen.go's header, the line the
// generator's ReadPin reads.
var pinLine = regexp.MustCompile(`(?m)^// gitleaks (v\S+), commit [0-9a-f]{40}, config/gitleaks\.toml$`)

// pinnedTag returns the gitleaks release tag rules_gen.go was generated from.
func pinnedTag(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("rules_gen.go")
	if err != nil {
		t.Fatal(err)
	}
	m := pinLine.FindSubmatch(b)
	if m == nil {
		t.Fatal("rules_gen.go records no gitleaks pin")
	}
	return string(m[1])
}

type leak struct {
	RuleID string `json:"RuleID"`
}

// TestParity runs each case through the gitleaks CLI with the pinned rules,
// its inline allow marker and decoding off as Match has them, and checks
// that the first rule gitleaks names in match order is the recorded one, or
// that it names none for a false case. TestGolden only holds Match to
// testdata/golden.json; this test alone shows those answers are gitleaks'.
// With gitleaksEnv set it fails rather than skip; without it, it runs the
// gitleaks on PATH, which must report the pinned tag, and skips if none.
func TestParity(t *testing.T) {
	bin, tag := parityBinary(t)
	box := newSandbox(t)
	version := box.version(t, bin)
	if strings.TrimPrefix(version, "v") != strings.TrimPrefix(tag, "v") {
		t.Fatalf("%s reports version %q, want %s", bin, version, tag)
	}
	want := readGolden(t)
	pos := make(map[string]int, len(rules))
	for i, r := range rules {
		pos[r.id] = i
	}
	rank := func(id string) int {
		if i, ok := pos[id]; ok {
			return i
		}
		return -1 // an id outside the table ranks first, so it fails the check
	}
	all := cases(t)
	t.Logf("gitleaks %s reports version %s; checking %d cases", bin, version, len(all))
	for name, s := range all {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := box.command(t.Context(), bin, scanArgs...)
			cmd.Stdin = strings.NewReader(s)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("gitleaks: %v: %s", err, stderr.Bytes())
			}
			var leaks []leak
			if err := json.Unmarshal(out, &leaks); err != nil {
				t.Fatalf("gitleaks report: %v", err)
			}
			var found []string
			first := ""
			for _, l := range leaks {
				found = append(found, l.RuleID)
				if first == "" || rank(l.RuleID) < rank(first) {
					first = l.RuleID
				}
			}
			if w := want[name]; first != w {
				t.Errorf("recorded %q, gitleaks found %q", w, found)
			}
		})
	}
}

// parityBinary returns the gitleaks binary TestParity runs and the tag it
// must report.
func parityBinary(t *testing.T) (bin, tag string) {
	t.Helper()
	bin, ok := os.LookupEnv(gitleaksEnv)
	if !ok {
		path, err := exec.LookPath("gitleaks")
		if err != nil {
			t.Skip("gitleaks is not on PATH, so the recorded answers were not re-derived against the gitleaks CLI; TestGolden still checks them against " + goldenFile)
		}
		return path, pinnedTag(t)
	}
	tag = os.Getenv(gitleaksVersionEnv)
	if tag == "" {
		t.Fatalf("%s is set and %s is empty", gitleaksEnv, gitleaksVersionEnv)
	}
	// A bare name would resolve through PATH, and a relative path against the
	// sandbox's directory.
	if !filepath.IsAbs(bin) {
		t.Fatalf("%s=%q is not an absolute path", gitleaksEnv, bin)
	}
	return bin, tag
}

// TestParityFailsClosed runs TestParity in a child test binary with a
// gitleaks binary it must refuse, and checks that the child fails and why.
func TestParityFailsClosed(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pinned := pinnedTag(t)
	missing := filepath.Join(t.TempDir(), "gitleaks")
	for _, tc := range []struct {
		name, want string
		script     bool // the case needs a shell-script stand-in
		env        func(dir string) []string
	}{
		{"missing explicit binary", missing, false, func(string) []string {
			return []string{gitleaksEnv + "=" + missing, gitleaksVersionEnv + "=" + pinned}
		}},
		{"explicit binary with an empty tag", "is empty", false, func(string) []string {
			return []string{gitleaksEnv + "=" + missing, gitleaksVersionEnv + "="}
		}},
		{"explicit binary by bare name", "not an absolute path", false, func(string) []string {
			return []string{gitleaksEnv + "=gitleaks", gitleaksVersionEnv + "=" + pinned}
		}},
		{"explicit binary not executable", "permission denied", true, func(dir string) []string {
			bin := filepath.Join(dir, "gitleaks")
			if err := os.Chmod(bin, 0o600); err != nil {
				t.Fatal(err)
			}
			return []string{gitleaksEnv + "=" + bin, gitleaksVersionEnv + "=" + pinned}
		}},
		{"explicit binary reports another version", `version "8.0.0"`, true, func(dir string) []string {
			return []string{gitleaksEnv + "=" + filepath.Join(dir, "gitleaks"), gitleaksVersionEnv + "=" + pinned}
		}},
		{"binary on PATH reports another version", `version "8.0.0"`, true, func(dir string) []string {
			return []string{"PATH=" + dir}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.script {
				if runtime.GOOS == "windows" {
					t.Skip("the stand-in is a shell script")
				}
				writeExecutable(t, filepath.Join(dir, "gitleaks"), []byte("#!/bin/sh\necho 8.0.0\n"))
			}
			cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestParity$", "-test.count=1")
			for _, kv := range os.Environ() {
				if k, _, _ := strings.Cut(kv, "="); k != gitleaksEnv && k != gitleaksVersionEnv {
					cmd.Env = append(cmd.Env, kv)
				}
			}
			cmd.Env = append(cmd.Env, tc.env(dir)...)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("TestParity passed:\n%s", out)
			}
			if !strings.Contains(string(out), tc.want) {
				t.Errorf("TestParity failed without naming %s:\n%s", tc.want, out)
			}
		})
	}
}

// sandbox is where TestParity runs gitleaks. The refresh hands it an
// unreviewed release, so the binary inherits no environment variable,
// gets only a PATH naming its own directory and an empty HOME, and runs in
// dir, which holds only the pinned config.
type sandbox struct {
	dir, home string
}

func newSandbox(t *testing.T) sandbox {
	t.Helper()
	f, err := os.Open("internal/gen/pinned/gitleaks.toml.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	box := sandbox{dir: t.TempDir(), home: t.TempDir()}
	if err := os.WriteFile(filepath.Join(box.dir, "gitleaks.toml"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return box
}

// scanArgs scan standard input and report every leak as JSON.
var scanArgs = []string{
	"stdin", "--config", "gitleaks.toml",
	"--ignore-gitleaks-allow", "--max-decode-depth=0", "--no-banner", "--log-level=error",
	"--exit-code=0", "--report-format=json", "--report-path=-",
}

func (b sandbox) command(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = b.dir
	cmd.Env = []string{"PATH=" + filepath.Dir(bin), "HOME=" + b.home}
	return cmd
}

// version returns what bin's version subcommand prints, run in b.
func (b sandbox) version(t *testing.T, bin string) string {
	t.Helper()
	cmd := b.command(t.Context(), bin, "version")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s version: %v: %s", bin, err, stderr.Bytes())
	}
	return strings.TrimSpace(string(out))
}

// TestMain runs the test binary as TestSandbox's gitleaks stand-in when it
// is started under that name.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "gitleaks" {
		os.Exit(standIn())
	}
	m.Run()
}

// standIn prints each environment variable, then the working directory and
// each of its entries, one per line.
func standIn() int {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var b strings.Builder
	for _, kv := range os.Environ() {
		fmt.Fprintf(&b, "env=%s\n", kv)
	}
	fmt.Fprintf(&b, "cwd=%s\n", cwd)
	for _, e := range entries {
		fmt.Fprintf(&b, "entry=%s\n", e.Name())
	}
	if _, err := os.Stdout.WriteString(b.String()); err != nil {
		return 1
	}
	return 0
}

// TestSandbox runs the test binary as gitleaks through sandbox.command and
// checks the environment, working directory and entries it reports.
func TestSandbox(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os/exec adds SYSTEMROOT to every child's environment on Windows")
	}
	t.Setenv("GITHUB_TOKEN", "sandbox-test-token")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "gitleaks")
	writeExecutable(t, bin, b)
	box := newSandbox(t)
	out, err := box.command(t.Context(), bin).Output()
	if err != nil {
		t.Fatal(err)
	}
	var env, entries []string
	var cwd string
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSuffix(line, "\n")
		if v, ok := strings.CutPrefix(line, "env="); ok {
			env = append(env, v)
		} else if v, ok := strings.CutPrefix(line, "cwd="); ok {
			cwd = v
		} else if v, ok := strings.CutPrefix(line, "entry="); ok {
			entries = append(entries, v)
		}
	}
	slices.Sort(env)
	if want := []string{"HOME=" + box.home, "PATH=" + filepath.Dir(bin)}; !slices.Equal(env, want) {
		t.Errorf("the binary's environment is %q, want %q", env, want)
	}
	want, err := filepath.EvalSymlinks(box.dir)
	if err != nil {
		t.Fatal(err)
	}
	if cwd != want {
		t.Errorf("working directory %q, want %q", cwd, want)
	}
	if !slices.Equal(entries, []string{"gitleaks.toml"}) {
		t.Errorf("working directory holds %q, want only gitleaks.toml", entries)
	}
}

// writeExecutable writes b to an executable dst. It writes under
// syscall.ForkLock, because a child forked while dst is open for writing
// keeps it busy and its exec fails with ETXTBSY: https://go.dev/issue/22315
func writeExecutable(t *testing.T, dst string, b []byte) {
	t.Helper()
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if err := os.WriteFile(dst, b, 0o700); err != nil {
		t.Fatal(err)
	}
}
