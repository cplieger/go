package importrules

import (
	"slices"
	"strconv"
	"strings"
)

type kind int

const (
	kindOnlyFrom kind = iota + 1
	kindNotFrom
	kindOnlyImports
	kindNeverReach
)

func (k kind) String() string {
	switch k {
	case kindOnlyFrom:
		return "OnlyFrom"
	case kindNotFrom:
		return "NotFrom"
	case kindOnlyImports:
		return "OnlyImports"
	case kindNeverReach:
		return "NeverReach"
	}
	return "Rule"
}

// patternRole is what a kind's patterns are, as a finding names them.
func (k kind) patternRole() string {
	if k == kindNeverReach {
		return "from"
	}
	return "importer"
}

// Rule is one import rule, built by [OnlyFrom], [NotFrom], [OnlyImports] or
// [NeverReach]. [Check] refuses the zero Rule.
type Rule struct {
	reason string
	// target is the guarded pattern, or the pkg pattern of an OnlyImports rule.
	target string
	// patterns are the importers, the from patterns or the allowed imports.
	patterns   []string
	kind       kind
	production bool
	deps       bool
}

// OnlyFrom refuses a direct import of any package matching target by a
// module package that matches none of importers. With no importers, no
// module package may import target.
func OnlyFrom(target string, importers ...string) Rule {
	return Rule{kind: kindOnlyFrom, target: target, patterns: slices.Clone(importers)}
}

// NotFrom refuses a direct import of any package matching target by a
// module package that matches one of importers.
func NotFrom(target string, importers ...string) Rule {
	return Rule{kind: kindNotFrom, target: target, patterns: slices.Clone(importers)}
}

// OnlyImports refuses a direct import, by a module package matching pkg,
// of a package that matches none of allowed. The standard library is
// always allowed, and so is a package matching pkg.
func OnlyImports(pkg string, allowed ...string) Rule {
	return Rule{kind: kindOnlyImports, target: pkg, patterns: slices.Clone(allowed)}
}

// NeverReach refuses any package matching one of from whose dependency
// closure contains a package matching target.
func NeverReach(target string, from ...string) Rule {
	return Rule{kind: kindNeverReach, target: target, patterns: slices.Clone(from)}
}

// Production exempts _test.go files and test variants from r.
func (r Rule) Production() Rule {
	r.production = true
	return r
}

// InDependencies extends an OnlyFrom or NotFrom rule from the module's
// packages to every non-standard package of each build's closure. On a
// NeverReach or OnlyImports rule, Check refuses it.
func (r Rule) InDependencies() Rule {
	r.deps = true
	return r
}

// Because sets the reason printed with each violation of r.
func (r Rule) Because(reason string) Rule {
	r.reason = reason
	return r
}

// label is the rule at index i of the rules as a violation names it: its
// head and its reason.
func (r *Rule) label(i int) string {
	if r.reason != "" {
		return r.head(i) + ": " + r.reason
	}
	return r.head(i)
}

// head is the rule at index i of the rules as a finding names it: its
// index, its kind and its modifiers. Its patterns are the caller's text, so
// a finding names them by number only.
func (r *Rule) head(i int) string {
	s := "rules[" + strconv.Itoa(i) + "] " + r.kind.String()
	if r.production {
		s += ", production"
	}
	if r.deps {
		s += ", in dependencies"
	}
	return s
}

// Option adds builds to the ones [Check] lists. The zero Option adds none.
type Option struct {
	builds []build
}

// build is one go list run: its GOOS and its build tags.
type build struct {
	goos string
	tags []string
}

// WithTags adds a build, with these tags, to the builds checked.
func WithTags(tags ...string) Option {
	return Option{builds: []build{{goos: defaultGOOS, tags: slices.Clone(tags)}}}
}

// WithGOOS adds a build for each of these GOOS values, untagged.
func WithGOOS(goos ...string) Option {
	o := Option{builds: make([]build, 0, len(goos))}
	for _, g := range goos {
		o.builds = append(o.builds, build{goos: g})
	}
	return o
}

// defaultGOOS is the build every Check lists, the one the images ship.
const defaultGOOS = "linux"

// resolve turns a pattern into an import-path pattern: "." is the module's
// root package and a "./" prefix is a path inside the module.
func resolve(module, pattern string) string {
	switch {
	case pattern == ".":
		return module
	case strings.HasPrefix(pattern, "./"):
		return module + "/" + strings.TrimPrefix(pattern, "./")
	}
	return pattern
}

// match reports whether path matches pattern, an import path or, ending in
// "/...", that path and everything beneath it.
func match(pattern, path string) bool {
	if tree, ok := strings.CutSuffix(pattern, "/..."); ok {
		return path == tree || strings.HasPrefix(path, tree+"/")
	}
	return path == pattern
}

func matchAny(patterns []string, path string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { return match(p, path) })
}
