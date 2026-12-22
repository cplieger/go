package importrules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/scanner"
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

	"github.com/cplieger/go/apptest/internal/ioclass"
)

// Check runs every rule against the module that holds the calling test's
// working directory, in the GOOS=linux untagged build, in each build an
// option adds, and over every .go file `./...` covers whatever its build
// constraints. It reports each violation and each pattern that matches no
// package with t.Errorf, and a refused rule or a module that cannot be
// listed with t.Fatalf. A failure names a rule by its index in rules, a
// pattern by its number and a build by its number (the default build is 1,
// the options' builds follow in order). It names a package whose import
// path is under the module's path by that path relative to the module's, a
// standard-library package by its path, and any other package as "a package
// outside the module". It never quotes the go command's output or a
// parser's or the file system's text.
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
		t.Errorf("importrules: %s", f)
	}
}

// moduleRoot is the directory of the go.mod that holds the working directory.
func moduleRoot(ctx context.Context) (string, error) {
	out, err := runGo(ctx, "", nil, "go env GOMOD", "env", "GOMOD")
	if err != nil {
		return "", err
	}
	gomod := strings.TrimSpace(string(out))
	if gomod == "" || gomod == os.DevNull {
		return "", errors.New("go env GOMOD: the working directory is in no module")
	}
	return filepath.Dir(gomod), nil
}

// runGo runs the go command with args and returns its output. Its error
// names the command by label and its failure by class: the command's stderr
// is discarded, since it can quote a path, a proxy URL or a module's text.
func runGo(ctx context.Context, dir string, env []string, label string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stderr = io.Discard
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, goFailure(ctx, err))
	}
	return out, nil
}

// errGoFailed is a go command that could not run for a reason of no other
// class.
var errGoFailed = errors.New("the command could not run")

// goFailure is err, a failed go command's, as its class: the end of ctx
// (which a killed command's exit status would hide), its exit status with
// the advice to run it by hand, a go command not found, or the I/O class of
// a failed start.
func goFailure(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return fmt.Errorf("exit status %d; run the command by hand in the module to see why", exit.ExitCode())
	}
	if errors.Is(err, exec.ErrNotFound) {
		return exec.ErrNotFound
	}
	if class := ioclass.Of(err); class != ioclass.ErrOther {
		return class
	}
	return errGoFailed
}

// listed is the part of one `go list -json` package Check reads.
type listed struct {
	Module *struct {
		Path string
	}
	Error      *struct{}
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
	// found holds each direct-import violation by its edge, so two that
	// render alike stay two findings. They are rendered once every build
	// has listed its standard-library packages.
	found map[edge]bool
	// reach holds, per NeverReach rule and importer-target pair, the
	// shortest path found.
	reach  map[reachKey][]string
	module string
	// ignore holds go.mod's ignore directives, as `go mod edit -json`
	// reports them.
	ignore []string
	// rules are the caller's, with their patterns resolved.
	rules []Rule
}

// edge is one violation of rule by importer's import of imp.
type edge struct {
	importer, imp string
	rule          int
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
		return nil, fmt.Errorf("go.mod cannot be read: %w", ioclass.Of(err))
	}
	// go test caches a pass on the files and variables the test process
	// reads, not on what the go list child reads, so the module's own
	// inputs that change the child's answer are read here. A dependency a
	// replace directive points at outside the module is not among them.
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
		std:          map[string]bool{},
		moduleListed: map[string]bool{},
		moduleAll:    map[string]bool{},
		nonStd:       map[string]bool{},
		found:        map[edge]bool{},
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
	for i, b := range builds {
		pkgs, err := c.list(ctx, dir, b, i+1)
		if err != nil {
			return nil, err
		}
		c.build(pkgs)
	}
	if err := c.walk(dir); err != nil {
		return nil, err
	}
	findings := c.reachFindings()
	for e := range c.found {
		findings = append(findings, fmt.Sprintf("%s imports %s (%s)", c.name(e.importer), c.name(e.imp), c.rules[e.rule].label(e.rule)))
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

// list runs go list for build n, b, with GOWORK=off, so a go.work cannot
// hide a violation the module's consumers would see.
func (c *checker) list(ctx context.Context, dir string, b build, n int) ([]listed, error) {
	args := []string{"list", "-e", "-deps", "-test", "-json"}
	if len(b.tags) > 0 {
		args = append(args, "-tags="+strings.Join(b.tags, ","))
	}
	label := fmt.Sprintf("go list in build %d", n)
	out, err := runGo(ctx, dir, []string{"GOWORK=off", "GOOS=" + b.goos}, label, append(args, "./...")...)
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
			return nil, fmt.Errorf("%s: its output is not JSON", label)
		}
		if p.Error != nil {
			// c.std gains this build's packages only after the listing,
			// so a standard package is named by its own record.
			who := outside
			switch base := basePackage(p.ImportPath); {
			case p.Standard:
				who = "package " + base
			case c.name(base) != outside:
				who = "package " + c.name(base)
			}
			return nil, fmt.Errorf("%s: %s does not load; run go list -deps -test ./... in the module, with that build's GOOS and tags and GOWORK=off, to see why", label, who)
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
		if r.production && test || !r.applies(importer, inModule) {
			continue
		}
		for _, imp := range imports {
			if c.refuses(r, importer, imp) {
				c.found[edge{importer: importer, imp: imp, rule: i}] = true
			}
		}
	}
}

func (r *Rule) applies(importer string, inModule bool) bool {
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
				shown[i] = c.name(p)
			}
			through = " through " + strings.Join(shown, ", ")
		}
		out = append(out, fmt.Sprintf("%s reaches %s%s (%s)", c.name(k.from), c.name(k.target), through, c.rules[k.rule].label(k.rule)))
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
				which := "the package pattern"
				if r.kind != kindOnlyImports {
					which = fmt.Sprintf("%s pattern %d", r.kind.patternRole(), j+1)
				}
				out = append(out, fmt.Sprintf("%s: %s matches no package the rule checks", r.head(i), which))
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

// name is path as a violation names it: a path under the module's own,
// whichever package imports it, by show; a standard-library package a build
// listed by its path; and any other package by its place alone, since its
// path comes from outside the module.
func (c *checker) name(path string) string {
	switch {
	case path == c.module || strings.HasPrefix(path, c.module+"/"):
		return c.show(path)
	case c.std[path]:
		return path
	}
	return outside
}

// outside names a package whose path comes from outside the module.
const outside = "a package outside the module"

// show is path, a package of the module, relative to it: "." for its root.
func (c *checker) show(path string) string {
	if path == c.module {
		return "."
	}
	return strings.TrimPrefix(path, c.module+"/")
}

// walk checks the direct-import rules on every .go file the `./...`
// pattern covers, whatever its build constraints. Opening the files also
// makes go test rerun the test when one is added.
func (c *checker) walk(root string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("the module tree cannot be walked: %w", ioclass.Of(err))
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return fmt.Errorf("the module tree cannot be walked: %w", ioclass.Of(err))
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return c.skipDir(path, rel, d.Name())
		}
		if !strings.HasSuffix(d.Name(), ".go") || ignoredName(d.Name()) {
			return nil
		}
		imports, err := fileImports(path, rel)
		if err != nil {
			return err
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

// fileImports returns the import paths of the Go file at path, rel to the
// module's root. Its error names rel, the position of the failure and its
// class, never the parser's text, which quotes the source.
func fileImports(path, rel string) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
	if list, ok := errors.AsType[scanner.ErrorList](err); ok && len(list) > 0 {
		first := slices.MinFunc(list, func(a, b *scanner.Error) int { return a.Pos.Offset - b.Pos.Offset })
		line, col := physical(fset, first.Pos.Offset)
		return nil, fmt.Errorf("%s:%d:%d: its imports do not parse", rel, line, col)
	}
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", rel, ioclass.Of(err))
	}
	imports := make([]string, 0, len(f.Imports))
	for _, imp := range f.Imports {
		ip, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			pos := fset.PositionFor(imp.Path.Pos(), false)
			return nil, fmt.Errorf("%s:%d:%d: an import path is not a valid string", rel, pos.Line, pos.Column)
		}
		imports = append(imports, ip)
	}
	return imports, nil
}

// physical returns the line and column of offset in the one file fset
// holds, ignoring //line directives, which can name another file.
func physical(fset *token.FileSet, offset int) (line, col int) {
	var file *token.File
	fset.Iterate(func(f *token.File) bool { file = f; return false })
	p := file.PositionFor(file.Pos(offset), false)
	return p.Line, p.Column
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
		return fmt.Errorf("%s/go.mod cannot be read: %w", rel, ioclass.Of(err))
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
	const label = "go mod edit -json"
	out, err := runGo(ctx, dir, nil, label, "mod", "edit", "-json")
	if err != nil {
		return nil, err
	}
	var mod struct{ Ignore []struct{ Path string } }
	if err := json.Unmarshal(out, &mod); err != nil {
		return nil, fmt.Errorf("%s: its output is not JSON", label)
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
