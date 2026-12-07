// Command refresh moves secretscan's gitleaks pin to the latest gitleaks
// release, or the one -release names, regenerates rules_gen.go and
// re-records testdata/golden.json with a build of the new rules.
//
//	go run ./refresh [-release <tag>] [-out <dir>]
//
// Run it from secretscan/internal/gen. It prints one line comparing
// secretscan's pin with the newest gitleaks release and cplieger/ci's pin,
// then "no change" or every path it would change. With -out it writes the
// proposal cplieger/ci's community data refresh opens a pull request from:
// proposal.json, files/, and, when something changed, title and body.md.
// It proposes nothing, and fails, when the new config holds a key or rule
// class this package does not know, a regex Go's regexp refuses, or when the
// gitleaks CLI of the new release disagrees with a re-recorded answer.
// GITHUB_TOKEN, when set, authenticates the GitHub API reads.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/secretscan/internal/gen"
)

func main() {
	release := flag.String("release", "", "move to this gitleaks release tag (default: the latest release)")
	out := flag.String("out", "", "write the proposal to this directory")
	flag.Parse()
	api := github{base: "https://api.github.com", web: "https://github.com", token: os.Getenv("GITHUB_TOKEN")}
	req := request{module: "../..", release: *release, out: *out, now: time.Now()}
	if err := run(context.Background(), os.Stdout, req, api, goCommand); err != nil {
		fmt.Fprintln(os.Stderr, "refresh:", err)
		os.Exit(1)
	}
}

type request struct {
	now                  time.Time
	module, release, out string
}

type goFunc func(ctx context.Context, dir string, env []string, args ...string) error

// The files a refresh may change, relative to the secretscan module; the
// proposal names them relative to the repository, under repoDir.
const (
	rulesFile  = "rules_gen.go"
	pinnedFile = "internal/gen/pinned/gitleaks.toml.gz"
	goldenFile = "testdata/golden.json"
	repoDir    = "secretscan/"
)

var generated = []string{rulesFile, pinnedFile, goldenFile}

func run(ctx context.Context, w io.Writer, req request, api github, goRun goFunc) error {
	old, err := snapshot(req.module)
	if err != nil {
		return err
	}
	from, err := gen.ReadPin(old[rulesFile])
	if err != nil {
		return err
	}
	to, pins, err := target(ctx, api, req, from.Tag)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintln(w, pins); err != nil {
		return err
	}
	var p proposal
	if to != from.Tag {
		if p, err = move(ctx, req.module, old, gen.Pin{Tag: to}, pins, api, goRun); err != nil {
			return err
		}
	}
	if req.out != "" {
		err = p.write(req.out)
	}
	if err != nil {
		return err
	}
	if to == from.Tag {
		_, err = fmt.Fprintf(w, "no change: the pin already names %s\n", to)
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "moved the pin from %s to %s\n", from.Tag, to)
	for _, path := range p.changed {
		fmt.Fprintf(&b, "changed %s%s\n", repoDir, path)
	}
	_, err = io.WriteString(w, b.String())
	return err
}

// target returns the release to move to and the line comparing the pins.
func target(ctx context.Context, api github, req request, pinned string) (to, pins string, err error) {
	rels, err := api.releases(ctx)
	if err != nil {
		return "", "", err
	}
	ciTag, err := api.ciPin(ctx)
	if err != nil {
		return "", "", err
	}
	if pins, err = lag(rels, pinned, ciTag, req.now); err != nil {
		return "", "", err
	}
	to = req.release
	if to == "" {
		to = rels[0].Tag
	}
	if !tagShape.MatchString(to) {
		return "", "", fmt.Errorf("gitleaks release tag %q: want v<major>.<minor>.<patch>", to)
	}
	return to, pins, nil
}

// move regenerates the module at to in a staged copy and returns the
// proposal of every generated file that changed.
func move(ctx context.Context, module string, old map[string][]byte, to gen.Pin, pins string, api github, goRun goFunc) (proposal, error) {
	from, err := gen.ReadPin(old[rulesFile])
	if err != nil {
		return proposal{}, err
	}
	pinned, err := gen.Decompress(old[pinnedFile])
	if err != nil {
		return proposal{}, fmt.Errorf("the pinned file: %w", err)
	}
	before, err := gen.Parse(from, pinned)
	if err != nil {
		return proposal{}, fmt.Errorf("the pinned file: %w", err)
	}
	if to.Commit, err = api.tagCommit(ctx, to.Tag); err != nil {
		return proposal{}, err
	}
	data, err := api.config(ctx, to.Commit)
	if err != nil {
		return proposal{}, err
	}
	after, err := gen.Parse(to, data)
	if err != nil {
		return proposal{}, fmt.Errorf("gitleaks %s config/gitleaks.toml: %w", to.Tag, err)
	}
	src, err := gen.Render(&after)
	if err != nil {
		return proposal{}, err
	}
	gz, err := gen.Compress(data)
	if err != nil {
		return proposal{}, err
	}
	bin, err := os.MkdirTemp("", "secretscan-gitleaks-")
	if err != nil {
		return proposal{}, err
	}
	defer os.RemoveAll(bin)
	err = api.install(ctx, to.Tag, bin)
	if err != nil {
		return proposal{}, err
	}
	golden, err := regolden(ctx, module, map[string][]byte{rulesFile: src, pinnedFile: gz}, bin, goRun)
	if err != nil {
		return proposal{}, err
	}
	content := map[string][]byte{rulesFile: src, pinnedFile: gz, goldenFile: golden}
	answers, err := changedAnswers(old[goldenFile], golden)
	if err != nil {
		return proposal{}, err
	}
	added, removed := diffIDs(before.IDs(), after.IDs())
	p := proposal{
		content: content,
		title:   title(from.Tag, to.Tag, added),
		body:    body(from, to, pins, added, removed, answers),
	}
	for _, path := range generated {
		if !bytes.Equal(old[path], content[path]) {
			p.changed = append(p.changed, path)
		}
	}
	return p, nil
}

// regolden writes files into a copy of module, re-records golden.json there
// and runs the parity test with the gitleaks binary in bin first on PATH.
// The copy is needed because the answers come from a build of the new rules.
func regolden(ctx context.Context, module string, files map[string][]byte, bin string, goRun goFunc) ([]byte, error) {
	stage, err := os.MkdirTemp("", "secretscan-refresh-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	if err := os.CopyFS(stage, os.DirFS(module)); err != nil {
		return nil, err
	}
	for path, b := range files {
		if err := os.WriteFile(filepath.Join(stage, filepath.FromSlash(path)), b, 0o600); err != nil {
			return nil, err
		}
	}
	env := []string{"GOWORK=off", "PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	if err := goRun(ctx, stage, env, "generate", "-run", "TestGolden", "."); err != nil {
		return nil, fmt.Errorf("re-record %s: %w", goldenFile, err)
	}
	if err := goRun(ctx, stage, env, "test", "-count=1", "-run", "^TestParity$", "."); err != nil {
		return nil, fmt.Errorf("the gitleaks CLI disagrees with a re-recorded answer: %w", err)
	}
	return os.ReadFile(filepath.Join(stage, filepath.FromSlash(goldenFile)))
}

// snapshot returns the content of each generated file under module, nil for
// one that does not exist.
func snapshot(module string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(generated))
	for _, path := range generated {
		b, err := os.ReadFile(filepath.Join(module, filepath.FromSlash(path)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		out[path] = b
	}
	return out, nil
}

// answer is a recorded case whose rule id moved; "" is no match.
type answer struct {
	name, from, to string
}

func changedAnswers(before, after []byte) ([]answer, error) {
	var old, cur map[string]string
	if len(before) > 0 {
		if err := json.Unmarshal(before, &old); err != nil {
			return nil, fmt.Errorf("the committed %s: %w", goldenFile, err)
		}
	}
	if err := json.Unmarshal(after, &cur); err != nil {
		return nil, fmt.Errorf("the re-recorded %s: %w", goldenFile, err)
	}
	var out []answer
	for _, name := range slices.Sorted(maps.Keys(cur)) {
		if was, ok := old[name]; ok && was != cur[name] {
			out = append(out, answer{name, was, cur[name]})
		}
	}
	return out, nil
}

func diffIDs(before, after []string) (added, removed []string) {
	for _, id := range after {
		if !slices.Contains(before, id) {
			added = append(added, id)
		}
	}
	for _, id := range before {
		if !slices.Contains(after, id) {
			removed = append(removed, id)
		}
	}
	return added, removed
}

// title sets the pull request's type: cplieger/go's cliff.toml skips chore
// commits, so a refresh must be feat or fix to cut a release.
func title(from, to string, added []string) string {
	kind := "fix"
	if len(added) > 0 {
		kind = "feat"
	}
	return fmt.Sprintf("%s(secretscan): update the gitleaks rules from %s to %s", kind, from, to)
}

// bodyLimit keeps a body under GitHub's 65,536-character cap on a pull
// request body with room to spare.
const bodyLimit = 60000

const cutNote = "\nThe list is cut here; testdata/golden.json in this diff holds every answer.\n"

func body(from, to gen.Pin, pins string, added, removed []string, answers []answer) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Moves secretscan's gitleaks pin from %#q to %#q (commit %#q).\n\n%s\n", from.Tag, to.Tag, to.Commit, pins)
	list := func(head string, ids []string) {
		if len(ids) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s\n\n", head)
		for _, id := range ids {
			fmt.Fprintf(&b, "- %#q\n", id)
		}
	}
	list("New rules (each needs a true case in the tests before CI passes):", added)
	list("Removed rules:", removed)
	b.WriteString("\nChanged answers (case: old rule, new rule; none is no match):\n\n")
	if len(answers) == 0 {
		b.WriteString("None.\n")
	}
	for _, a := range answers {
		line := fmt.Sprintf("- %#q: %s, %s\n", a.name, orNone(a.from), orNone(a.to))
		if b.Len()+len(line)+len(cutNote) > bodyLimit {
			b.WriteString(cutNote)
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

func orNone(id string) string {
	if id == "" {
		return "none"
	}
	return fmt.Sprintf("%#q", id)
}

// proposal is what a refresh changed: the zero proposal changes nothing.
type proposal struct {
	content     map[string][]byte
	title, body string
	changed     []string
}

// write writes dir in the proposal format of cplieger/ci's
// docs/workflows.md, with the title and body only when something changed.
func (p proposal) write(dir string) error {
	var changes []string
	for _, path := range p.changed {
		changes = append(changes, repoDir+path)
		dest := filepath.Join(dir, "files", filepath.FromSlash(repoDir+path))
		if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(dest, p.content[path], 0o600); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if len(changes) > 0 {
		if err := os.WriteFile(filepath.Join(dir, "title"), []byte(p.title+"\n"), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "body.md"), []byte(p.body), 0o600); err != nil {
			return err
		}
	}
	manifest, err := json.Marshal(struct {
		Changes []string `json:"changes"`
	}{Changes: append([]string{}, changes...)})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "proposal.json"), append(manifest, '\n'), 0o600)
}

// goCommand runs go in dir. It drops CI from the environment, since the
// golden test refuses to re-record under CI and this run re-records on
// purpose, in a staged copy.
func goCommand(ctx context.Context, dir string, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CI=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
	}
	return nil
}
