package alertrules

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cplieger/go/apptest/internal/ioclass"
	"go.yaml.in/yaml/v4"
)

// Rule is one alerting rule of a rule file.
type Rule struct {
	Labels, Annotations     map[string]string
	Group, Alert, Expr, For string
}

// Load returns every alerting rule of the rule file at path, in file order.
// A file that is missing, unreadable, not of the ruler's shape or holds no
// alerting rule fails the test.
func Load(t testing.TB, path string) []Rule {
	t.Helper()
	placed, err := load(anyRuleRole, path)
	if err != nil {
		t.Fatalf("alertrules: %v", err)
	}
	rules := make([]Rule, len(placed))
	for i := range placed {
		rules[i] = placed[i].Rule
	}
	return rules
}

// fileRole names a file in a failure by the part it plays, never by its
// path, and gives the shape a decode failure of it names.
type fileRole struct {
	name, shape string
}

const rulerShape = "the ruler's file shape"

var (
	promqlRole   = fileRole{name: "promql.yaml", shape: rulerShape}
	logqlRole    = fileRole{name: "logql.yaml", shape: rulerShape}
	anyRuleRole  = fileRole{name: "the rule file", shape: rulerShape}
	promtoolRole = fileRole{name: "promql_test.yaml", shape: "promtool's test file shape"}
)

// site is the subject a finding starts with, such as a rule or a selector
// of one, built from positions and fixed text only.
type site string

// placedRule is an alerting rule and where its file holds it.
type placedRule struct {
	// at names the rule in a finding: its number among the file's rules,
	// the line it starts on and the file's role.
	at site
	Rule
}

// ruleFile is the ruler's file shape, every field it accepts declared so
// that a misspelt key fails the load.
type ruleFile struct {
	Groups []struct {
		Labels      map[string]string `yaml:"labels"`
		Name        string            `yaml:"name"`
		Interval    string            `yaml:"interval"`
		QueryOffset string            `yaml:"query_offset"`
		Rules       []struct {
			Labels        map[string]string `yaml:"labels"`
			Annotations   map[string]string `yaml:"annotations"`
			Alert         string            `yaml:"alert"`
			Record        string            `yaml:"record"`
			Expr          string            `yaml:"expr"`
			For           string            `yaml:"for"`
			KeepFiringFor string            `yaml:"keep_firing_for"`
		} `yaml:"rules"`
		Limit int `yaml:"limit"`
	} `yaml:"groups"`
}

// load returns the alerting rules of the rule file at path. The whole file
// is decoded first, so a shape error anywhere comes before any other
// refusal; the lines that name groups and rules come from the composed
// node tree.
func load(role fileRole, path string) ([]placedRule, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", role.name, ioclass.Of(err))
	}
	var f ruleFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err = dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, decodeError(role, data, err)
	}
	var root yaml.Node
	if err = yaml.Unmarshal(data, &root); err != nil {
		return nil, decodeError(role, data, err)
	}
	out, err := alertingRules(role, &f, &root)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s holds no alerting rule", role.name)
	}
	return out, nil
}

// alertingRules returns the alerting rules of f, each named by its place
// in root, refusing a group with no name and a rule with no expr or not
// exactly one of alert and record.
func alertingRules(role fileRole, f *ruleFile, root *yaml.Node) ([]placedRule, error) {
	groupLines, ruleLines := entryLines(root, f)
	var out []placedRule
	n := 0
	for gi := range f.Groups {
		g := &f.Groups[gi]
		if g.Name == "" {
			return nil, fmt.Errorf("%s has no name", entrySite("group", gi+1, groupLines[gi], role))
		}
		for ri := range g.Rules {
			r := &g.Rules[ri]
			n++
			at := entrySite("rule", n, ruleLines[gi][ri], role)
			if (r.Alert == "") == (r.Record == "") || r.Expr == "" {
				return nil, fmt.Errorf("%s needs an expr and exactly one of alert and record", at)
			}
			if r.Alert != "" {
				out = append(out, placedRule{at: at, Group: g.Name, Alert: r.Alert, Expr: r.Expr, For: r.For, Labels: r.Labels, Annotations: r.Annotations})
			}
		}
	}
	return out, nil
}

// entrySite names entry n of a file, with its line when the walk found one.
func entrySite(what string, n, line int, role fileRole) site {
	if line == 0 {
		return site(fmt.Sprintf("%s %d of %s", what, n, role.name))
	}
	return site(fmt.Sprintf("%s %d (line %d) of %s", what, n, line, role.name))
}

// entryLines returns the line of each group f holds and of each of its
// rules, read from root, the same file composed as nodes. The walk keeps
// the entries the typed decode keeps, skipping null ones. An entry brought
// in by an alias is named by the alias's line. Where the walk and f do not
// agree, as with a merge key, the line is 0.
func entryLines(root *yaml.Node, f *ruleFile) (groups []int, rules [][]int) {
	groups = make([]int, len(f.Groups))
	rules = make([][]int, len(f.Groups))
	for gi := range f.Groups {
		rules[gi] = make([]int, len(f.Groups[gi].Rules))
	}
	var doc *yaml.Node
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		doc = root.Content[0]
	}
	gnodes, guse := entries(mapValue(doc, "groups"))
	if len(gnodes) != len(f.Groups) {
		return groups, rules
	}
	for gi, g := range gnodes {
		groups[gi] = lineOf(g, guse)
		rnodes, ruse := entries(mapValue(g, "rules"))
		if len(rnodes) != len(rules[gi]) {
			continue
		}
		for ri, r := range rnodes {
			rules[gi][ri] = lineOf(r, ruse)
		}
	}
	return groups, rules
}

// resolve follows n through aliases to the node they name.
func resolve(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// mapValue is the value of key in the mapping m, or nil.
func mapValue(m *yaml.Node, key string) *yaml.Node {
	m = resolve(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// entries returns the non-null items of the sequence seq, and, when seq is
// an alias, the alias's line, which names every item it brings in.
func entries(seq *yaml.Node) (items []*yaml.Node, use int) {
	if seq != nil && seq.Kind == yaml.AliasNode {
		use = seq.Line
	}
	s := resolve(seq)
	if s == nil || s.Kind != yaml.SequenceNode {
		return nil, use
	}
	for _, it := range s.Content {
		if r := resolve(it); r != nil && (r.Kind != yaml.ScalarNode || r.Tag != "!!null") {
			items = append(items, it)
		}
	}
	return items, use
}

// lineOf is the line that names the entry n: use when its sequence came
// through an alias, else n's own line, an alias's where n is one.
func lineOf(n *yaml.Node, use int) int {
	if use != 0 {
		return use
	}
	return n.Line
}

// decodeError names a YAML decode failure of the file by its class and the
// line and column the decoder gives, never by the decoder's text, which
// quotes the file. A failure before the decoder builds a value is not YAML;
// one while it builds a value does not fit the role's shape. A reader
// failure gives only a byte index, from which data gives the position.
func decodeError(role fileRole, data []byte, err error) error {
	var le *yaml.LoadError
	if !errors.As(err, &le) {
		return fmt.Errorf("%s cannot be decoded", role.name)
	}
	what := "is not YAML"
	if le.Stage == yaml.ResolverStage || le.Stage == yaml.ConstructorStage {
		what = "does not fit " + role.shape
	}
	line, col := le.Mark.Line, le.Mark.Column
	if line == 0 && le.Mark.Index > 0 && le.Mark.Index <= len(data) {
		before := data[:le.Mark.Index]
		start := bytes.LastIndexByte(before, '\n') + 1
		line, col = bytes.Count(before, []byte{'\n'})+1, utf8.RuneCount(before[start:])+1
	}
	if line == 0 {
		return fmt.Errorf("%s %s", role.name, what)
	}
	return fmt.Errorf("%s %s at line %d, column %d", role.name, what, line, col)
}

// checkReleased holds the file's alerts to released: every alert in the
// file maps to "", and every other key to an alert in the file or to
// "removed: " and its reason. A key is named by its number in name order,
// since a finding shows no alert name.
func checkReleased(role fileRole, rules []placedRule, released map[string]string) []string {
	var out []string
	inFile := make(map[string]bool, len(rules))
	for i := range rules {
		r := &rules[i]
		inFile[r.Alert] = true
		v, ok := released[r.Alert]
		switch {
		case !ok:
			out = append(out, string(r.at)+": its alert is not in Released")
		case v != "":
			out = append(out, string(r.at)+`: its alert is in the file, so Released must map it to "", not to a successor or a removal`)
		}
	}
	for k, name := range sortedKeys(released) {
		v := released[name]
		if inFile[name] {
			continue
		}
		key := fmt.Sprintf("%s: Released key %d (in name order)", role.name, k+1)
		reason, removed := strings.CutPrefix(v, removedPrefix)
		switch {
		case v == "":
			out = append(out, key+` maps to "", as shipped, but no alert in the file has its name`)
		case removed && strings.TrimSpace(reason) != "":
		case removed:
			out = append(out, key+" gives no removal reason")
		case !inFile[v]:
			out = append(out, key+" names a successor that is not an alert in the file")
		}
	}
	return out
}

const removedPrefix = "removed: "
