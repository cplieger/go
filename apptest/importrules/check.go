package importrules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Check runs every rule against the module that holds the calling test's
// working directory, in the GOOS=linux untagged build, in each build an
// option adds, and over every .go file `./...` covers whatever its build
// constraints. It reports each violation and each pattern that matches no
// package with t.Errorf, and a refused rule or a module that cannot be
// listed with t.Fatalf.
func Check(t testing.TB, rules []Rule, opts ...Option) {
	t.Helper()
	root, err := moduleRoot(t.Context())
	if err != nil {
		t.Fatalf("importrules: %v", err)
	}
	builds := []build{{goos: defaultGOOS}}
	for _, o := range opts {
		builds = append(builds, o.builds...)
	}
	findings, err := check(t.Context(), root, rules, builds)
	if err != nil {
		t.Fatalf("importrules: %v", err)
	}
	for _, f := range findings {
		t.Errorf("%s", f)
	}
}

// moduleRoot is the directory of the go.mod that holds the working directory.
func moduleRoot(ctx context.Context) (string, error) {
	out, err := runGo(ctx, "", nil, "env", "GOMOD")
	if err != nil {
		return "", err
	}
	gomod := strings.TrimSpace(string(out))
	if gomod == "" || gomod == os.DevNull {
		return "", errors.New("go env GOMOD: the working directory is in no module")
	}
	return filepath.Dir(gomod), nil
}

func runGo(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// listed is the part of one `go list -json` package Check reads.
type listed struct {
	Module *struct {
		Path string
	}
	Error *struct {
		Err string
	}
	ImportPath string
	Imports    []string
	Standard   bool
}

// checker holds one call's rules, resolved, and what the builds and the
// source walk found.
type checker struct {
	// std records the standard-library packages the builds listed.
	std map[string]bool
	// moduleListed and moduleAll are the module's packages in the builds,
	// and in the builds or the source walk; nonStd is every listed
	// non-standard package.
	moduleListed, moduleAll, nonStd map[string]bool
	found                           map[string]bool
	// reach holds, per NeverReach rule and importer-target pair, the
	// shortest path found.
	reach  map[reachKey][]string
	module string
	// ignore holds go.mod's ignore directives, as `go mod edit -json`
	// reports them.
	ignore []string
	// rules are resolved; given are as the caller wrote them, for labels.
	rules, given []Rule
}

type reachKey struct {
	from, target string
	rule         int
}

func check(ctx context.Context, dir string, rules []Rule, builds []build) ([]string, error) {
	if err := validate(rules); err != nil {
		return nil, err
	}
	gomod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return nil, err
	}
	// go test caches a pass on the files and variables the test process
	// reads, not on what the go list child reads, so each input that
	// changes the child's answer is read here.
	_, _ = os.ReadFile(filepath.Join(dir, "go.sum"))
	for _, name := range []string{"GOFLAGS", "GOARCH", "CGO_ENABLED", "GOEXPERIMENT"} {
		_ = os.Getenv(name)
	}
	module, err := modulePath(gomod)
	if err != nil {
		return nil, err
	}
	ignore, err := ignoreDirectives(ctx, dir)
	if err != nil {
		return nil, err
	}
	c := &checker{
		module:       module,
		ignore:       ignore,
		rules:        make([]Rule, len(rules)),
		given:        rules,
		std:          map[string]bool{},
		moduleListed: map[string]bool{},
		moduleAll:    map[string]bool{},
		nonStd:       map[string]bool{},
		found:        map[string]bool{},
		reach:        map[reachKey][]string{},
	}
	for i, r := range rules {
		r.target = resolve(module, r.target)
		r.patterns = slices.Clone(r.patterns)
		for j, p := range r.patterns {
			r.patterns[j] = resolve(module, p)
		}
		c.rules[i] = r
	}
	for _, b := range builds {
		pkgs, err := list(ctx, dir, b)
		if err != nil {
			return nil, err
		}
		c.build(pkgs)
	}
	if err := c.walk(dir); err != nil {
		return nil, err
	}
	findings := c.reachFindings()
	for v := range c.found {
		findings = append(findings, v)
	}
	findings = append(findings, c.stale()...)
	slices.Sort(findings)
	return findings, nil
}

func validate(rules []Rule) error {
	if len(rules) == 0 {
		return errors.New("no rule")
	}
	for i, r := range rules {
		at := fmt.Sprintf("rules[%d] %s", i, r.kind)
		switch {
		case r.kind == 0:
			return fmt.Errorf("rules[%d]: the zero Rule", i)
		case r.target == "" || slices.Contains(r.patterns, ""):
			return fmt.Errorf("%s: an empty pattern", at)
		case r.kind == kindNeverReach && len(r.patterns) == 0:
			return fmt.Errorf("%s: no from pattern", at)
		case r.kind == kindNotFrom && len(r.patterns) == 0:
			return fmt.Errorf("%s: no importer pattern", at)
		case r.deps && (r.kind == kindNeverReach || r.kind == kindOnlyImports):
			return fmt.Errorf("%s: InDependencies applies to OnlyFrom and NotFrom only", at)
		}
	}
	return nil
}

func modulePath(gomod []byte) (string, error) {
	for line := range strings.Lines(string(gomod)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "module" {
			continue
		}
		if p, err := strconv.Unquote(fields[1]); err == nil {
			return p, nil
		}
		return fields[1], nil
	}
	return "", errors.New("go.mod: no module line")
}

// list runs go list for one build with GOWORK=off, so a go.work cannot
// hide a violation the module's consumers would see.
func list(ctx context.Context, dir string, b build) ([]listed, error) {
	args := []string{"list", "-e", "-deps", "-test", "-json"}
	if len(b.tags) > 0 {
		args = append(args, "-tags="+strings.Join(b.tags, ","))
	}
	out, err := runGo(ctx, dir, []string{"GOWORK=off", "GOOS=" + b.goos}, append(args, "./...")...)
	if err != nil {
		return nil, err
	}
	var pkgs []listed
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listed
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("go list (GOOS=%s): %w", b.goos, err)
		}
		if p.Error != nil {
			return nil, fmt.Errorf("go list (GOOS=%s, tags %q): package %s: %s", b.goos, b.tags, p.ImportPath, p.Error.Err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs, nil
}

func (c *checker) build(pkgs []listed) {
	byPath := make(map[string]*listed, len(pkgs))
	for i := range pkgs {
		p := &pkgs[i]
		byPath[p.ImportPath] = p
		base := basePackage(p.ImportPath)
		switch {
		case p.Standard:
			c.std[base] = true
		case c.inModule(p):
			c.moduleListed[base] = true
			c.moduleAll[base] = true
			c.nonStd[base] = true
		default:
			c.nonStd[base] = true
		}
	}
	for i := range pkgs {
		p := &pkgs[i]
		if p.Standard {
			continue
		}
		imports := make([]string, len(p.Imports))
		for j, imp := range p.Imports {
			imports[j] = basePackage(imp)
		}
		c.direct(basePackage(p.ImportPath), c.inModule(p), p.ImportPath != basePackage(p.ImportPath), imports)
	}
	for i := range pkgs {
		if c.inModule(&pkgs[i]) {
			c.reachFrom(&pkgs[i], byPath)
		}
	}
}

func (c *checker) inModule(p *listed) bool {
	return p.Module != nil && p.Module.Path == c.module
}

// standard reports whether path is a standard-library package: as a build
// listed it, or, for an import only the source walk saw, by the go
// command's rule that a standard path's first element has no dot.
func (c *checker) standard(path string) bool {
	if c.std[path] {
		return true
	}
	if c.nonStd[path] {
		return false
	}
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// direct checks the OnlyFrom, NotFrom and OnlyImports rules on importer's
// direct imports. test marks a test variant or a _test.go file.
func (c *checker) direct(importer string, inModule, test bool, imports []string) {
	for i := range c.rules {
		r := &c.rules[i]
		if r.production && test || !c.applies(r, importer, inModule) {
			continue
		}
		for _, imp := range imports {
			if c.refuses(r, importer, imp) {
				c.found[fmt.Sprintf("%s imports %s (%s)", c.show(importer), c.show(imp), c.given[i].label())] = true
			}
		}
	}
}

// applies reports whether r checks importer's direct imports.
func (c *checker) applies(r *Rule, importer string, inModule bool) bool {
	switch r.kind {
	case kindOnlyFrom, kindNotFrom:
		return (inModule || r.deps) && !match(r.target, importer) && matchAny(r.patterns, importer) == (r.kind == kindNotFrom)
	case kindOnlyImports:
		return inModule && match(r.target, importer)
	default:
		// A NeverReach rule reads the whole import graph, in reachFrom.
		return false
	}
}

// refuses reports whether r, applying to importer, refuses its import of imp.
func (c *checker) refuses(r *Rule, importer, imp string) bool {
	if r.kind == kindOnlyImports {
		return imp != "C" && !c.standard(imp) && !match(r.target, imp) && !matchAny(r.patterns, imp)
	}
	return imp != importer && match(r.target, imp)
}

// reachFrom records, for each NeverReach rule whose from matches p, the
// shortest import path from p to each package matching its target.
func (c *checker) reachFrom(p *listed, byPath map[string]*listed) {
	from := basePackage(p.ImportPath)
	test := p.ImportPath != from
	for i := range c.rules {
		r := &c.rules[i]
		if r.kind != kindNeverReach || r.production && test || !matchAny(r.patterns, from) {
			continue
		}
		for target, path := range shortestReach(p.ImportPath, r.target, byPath) {
			c.record(reachKey{rule: i, from: from, target: target}, path)
		}
	}
}

// shortestReach searches breadth first from start over one build's
// listing and returns the path to each package matching target. The search
// stops at a target, so a target reached only through another is reported
// once.
func shortestReach(start, target string, byPath map[string]*listed) map[string][]string {
	from := basePackage(start)
	found := map[string][]string{}
	parent := map[string]string{start: ""}
	queue := []string{start}
	for len(queue) > 0 {
		node := byPath[queue[0]]
		queue = queue[1:]
		if node == nil {
			continue
		}
		for _, imp := range node.Imports {
			if _, seen := parent[imp]; seen {
				continue
			}
			parent[imp] = node.ImportPath
			if base := basePackage(imp); base != from && match(target, base) {
				found[base] = pathTo(parent, imp, from)
				continue
			}
			queue = append(queue, imp)
		}
	}
	return found
}

// pathTo is the folded packages between the search's start and n, both
// excluded, without from's own test variants.
func pathTo(parent map[string]string, n, from string) []string {
	var path []string
	for p := parent[n]; parent[p] != ""; p = parent[p] {
		if base := basePackage(p); base != from {
			path = append(path, base)
		}
	}
	slices.Reverse(path)
	return slices.Compact(path)
}

func (c *checker) record(k reachKey, path []string) {
	old, ok := c.reach[k]
	if !ok || len(path) < len(old) || len(path) == len(old) && slices.Compare(path, old) < 0 {
		c.reach[k] = path
	}
}

func (c *checker) reachFindings() []string {
	out := make([]string, 0, len(c.reach))
	for k, path := range c.reach {
		through := ""
		if len(path) > 0 {
			shown := make([]string, len(path))
			for i, p := range path {
				shown[i] = c.show(p)
			}
			through = " through " + strings.Join(shown, ", ")
		}
		out = append(out, fmt.Sprintf("%s reaches %s%s (%s)", c.show(k.from), c.show(k.target), through, c.given[k.rule].label()))
	}
	return out
}

// stale reports each pattern that names no package its rule checks, so a
// rule whose package was renamed fails instead of passing forever. A
// target may match nothing.
func (c *checker) stale() []string {
	var out []string
	for i := range c.rules {
		r := &c.rules[i]
		pools := [2]map[string]bool{c.moduleAll}
		patterns := r.patterns
		switch {
		case r.kind == kindOnlyImports:
			patterns = []string{r.target}
		case r.kind == kindNeverReach:
			pools[0] = c.moduleListed
		case r.deps:
			pools[1] = c.nonStd
		}
		for j, p := range patterns {
			if !matchAnyKey(pools[0], p) && !matchAnyKey(pools[1], p) {
				shown := c.given[i].target
				if r.kind != kindOnlyImports {
					shown = c.given[i].patterns[j]
				}
				out = append(out, fmt.Sprintf("rules[%d] (%s): pattern %s matches no package the rule checks", i, c.given[i].label(), shown))
			}
		}
	}
	return out
}

func matchAnyKey(pool map[string]bool, pattern string) bool {
	for p := range pool {
		if match(pattern, p) {
			return true
		}
	}
	return false
}

// show is path as a violation names it: relative to the module, "." for
// its root, and whole outside it.
func (c *checker) show(path string) string {
	if path == c.module {
		return "."
	}
	if rel, ok := strings.CutPrefix(path, c.module+"/"); ok {
		return rel
	}
	return path
}

// walk checks the direct-import rules on every .go file the `./...`
// pattern covers, whatever its build constraints. Opening the files also
// makes go test rerun the test when one is added.
func (c *checker) walk(root string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return c.skipDir(path, rel, d.Name())
		}
		if !strings.HasSuffix(d.Name(), ".go") || ignoredName(d.Name()) {
			return nil
		}
		imports, err := fileImports(path)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		importer := c.module
		if dir := filepath.ToSlash(filepath.Dir(rel)); dir != "." {
			importer += "/" + dir
		}
		c.moduleAll[importer] = true
		c.direct(importer, true, strings.HasSuffix(d.Name(), "_test.go"), imports)
		return nil
	})
}

func fileImports(path string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	imports := make([]string, 0, len(f.Imports))
	for _, imp := range f.Imports {
		ip, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, err
		}
		imports = append(imports, ip)
	}
	return imports, nil
}

// skipDir returns fs.SkipDir for a directory `./...` leaves out: testdata,
// one named with a leading "." or "_", one inside a vendor directory (a
// directory named vendor is itself a package), one a go.mod ignore
// directive names, and another module's root.
func (c *checker) skipDir(path, rel, name string) error {
	if c.ignored(rel) {
		return fs.SkipDir
	}
	if rel == "." {
		return nil
	}
	if name == "testdata" || ignoredName(name) || pathpkg.Base(pathpkg.Dir(rel)) == "vendor" {
		return fs.SkipDir
	}
	if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
		return fs.SkipDir
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// ignored reports whether an ignore directive covers the directory rel, the
// module root included, as cmd/go's search.IgnorePatterns.ShouldIgnore
// matches it: "./p" names p at the module root, "p" a directory path p at
// any depth, each with its tree.
func (c *checker) ignored(rel string) bool {
	dir := slashed(rel)
	for _, d := range c.ignore {
		p, rooted := strings.CutPrefix(d, "./")
		p = slashed(p)
		if rooted && strings.HasPrefix(dir, p) || !rooted && strings.Contains(dir, p) {
			return true
		}
	}
	return false
}

// slashed adds a leading and a trailing slash where p lacks one, as cmd/go's
// search.normalizePath does.
func slashed(p string) string {
	p = filepath.ToSlash(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// ignoreDirectives returns the paths of the ignore directives in dir's go.mod.
func ignoreDirectives(ctx context.Context, dir string) ([]string, error) {
	out, err := runGo(ctx, dir, nil, "mod", "edit", "-json")
	if err != nil {
		return nil, err
	}
	var mod struct{ Ignore []struct{ Path string } }
	if err := json.Unmarshal(out, &mod); err != nil {
		return nil, fmt.Errorf("go mod edit -json: %w", err)
	}
	paths := make([]string, len(mod.Ignore))
	for i, d := range mod.Ignore {
		paths[i] = d.Path
	}
	return paths, nil
}

// ignoredName reports a name the go command ignores (`go help packages`).
func ignoredName(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// basePackage folds a test variant ("p [p.test]", "p_test [p.test]") and
// the generated test main ("p.test") into p. Only the variant suffix names a
// test: a directory named p_test is a package of its own.
func basePackage(importPath string) string {
	path, variant, ok := strings.Cut(importPath, " ")
	if !ok {
		return strings.TrimSuffix(path, ".test")
	}
	if tested := strings.TrimSuffix(strings.Trim(variant, "[]"), ".test"); path == tested+"_test" {
		return tested
	}
	return path
}
