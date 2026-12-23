package alertrules

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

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
	placed, err := load("the rule file", path)
	if err != nil {
		t.Fatalf("alertrules: %v", err)
	}
	rules := make([]Rule, len(placed))
	for i := range placed {
		rules[i] = placed[i].Rule
	}
	return rules
}

// placedRule is an alerting rule and where its file holds it.
type placedRule struct {
	// at names the rule in a finding: its number among the file's rules,
	// the line its entry starts on and the file's role.
	at string
	Rule
}

// ruleFile is the ruler's file shape. Each group and each rule is decoded
// from its own node, so a refusal can name its position, and every field
// the ruler accepts is declared, so that a misspelt key fails the load.
type ruleFile struct {
	Groups []yaml.Node `yaml:"groups"`
}

type ruleGroup struct {
	Labels      map[string]string `yaml:"labels"`
	Name        string            `yaml:"name"`
	Interval    string            `yaml:"interval"`
	QueryOffset string            `yaml:"query_offset"`
	Rules       []yaml.Node       `yaml:"rules"`
	Limit       int               `yaml:"limit"`
}

type ruleEntry struct {
	Labels        map[string]string `yaml:"labels"`
	Annotations   map[string]string `yaml:"annotations"`
	Alert         string            `yaml:"alert"`
	Record        string            `yaml:"record"`
	Expr          string            `yaml:"expr"`
	For           string            `yaml:"for"`
	KeepFiringFor string            `yaml:"keep_firing_for"`
}

// rulerShape is the shape a rule file's decode failure names.
const rulerShape = "the ruler's file shape"

// load returns the alerting rules of the rule file at path, named in
// failures by file, its role, such as promql.yaml, and never by its path.
func load(file, path string) ([]placedRule, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", file, ioclass.Of(err))
	}
	var f ruleFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, decodeError(file, rulerShape, err)
	}
	var out []placedRule
	n := 0
	for gi := range f.Groups {
		rules, err := groupRules(file, gi, &f.Groups[gi], &n)
		if err != nil {
			return nil, err
		}
		out = append(out, rules...)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s holds no alerting rule", file)
	}
	return out, nil
}

// groupRules returns the alerting rules of group gi, decoded from node,
// refusing a group with no name and a rule with no expr or not exactly one
// of alert and record. n counts the file's rules before the group's.
func groupRules(file string, gi int, node *yaml.Node, n *int) ([]placedRule, error) {
	var g ruleGroup
	if err := node.Load(&g, yaml.WithKnownFields()); err != nil {
		return nil, decodeError(file, rulerShape, err)
	}
	if g.Name == "" {
		return nil, fmt.Errorf("group %d (line %d) of %s has no name", gi+1, node.Line, file)
	}
	var out []placedRule
	for ri := range g.Rules {
		rn := &g.Rules[ri]
		*n++
		var e ruleEntry
		if err := rn.Load(&e, yaml.WithKnownFields()); err != nil {
			return nil, decodeError(file, rulerShape, err)
		}
		at := fmt.Sprintf("rule %d (line %d) of %s", *n, rn.Line, file)
		if (e.Alert == "") == (e.Record == "") || e.Expr == "" {
			return nil, fmt.Errorf("%s needs an expr and exactly one of alert and record", at)
		}
		if e.Alert != "" {
			out = append(out, placedRule{at: at, Group: g.Name, Alert: e.Alert, Expr: e.Expr, For: e.For, Labels: e.Labels, Annotations: e.Annotations})
		}
	}
	return out, nil
}

// decodeError names a YAML decode failure of file by its class and the
// line and column the decoder gives, never by the decoder's text, which
// quotes the file. A failure before the decoder builds a value is not YAML;
// one while it builds a value does not fit shape.
func decodeError(file, shape string, err error) error {
	var le *yaml.LoadError
	if !errors.As(err, &le) {
		return fmt.Errorf("%s cannot be decoded", file)
	}
	what := "is not YAML"
	if le.Stage == yaml.ResolverStage || le.Stage == yaml.ConstructorStage {
		what = "does not fit " + shape
	}
	if le.Mark.Line == 0 {
		return fmt.Errorf("%s %s", file, what)
	}
	return fmt.Errorf("%s %s at line %d, column %d", file, what, le.Mark.Line, le.Mark.Column)
}

// checkReleased holds file's alerts to released: every alert in the file
// maps to "", and every other key to an alert in the file or to "removed: "
// and its reason. A key is named by its number in name order, since a
// finding shows no alert name.
func checkReleased(file string, rules []placedRule, released map[string]string) []string {
	var out []string
	inFile := make(map[string]bool, len(rules))
	for i := range rules {
		r := &rules[i]
		inFile[r.Alert] = true
		v, ok := released[r.Alert]
		switch {
		case !ok:
			out = append(out, r.at+": its alert is not in Released")
		case v != "":
			out = append(out, r.at+`: its alert is in the file, so Released must map it to "", not to a successor or a removal`)
		}
	}
	for k, name := range sortedKeys(released) {
		v := released[name]
		if inFile[name] {
			continue
		}
		key := fmt.Sprintf("%s: Released key %d (in name order)", file, k+1)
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
