package alertrules

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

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
	rules, err := load(path)
	if err != nil {
		t.Fatalf("alertrules: %v", err)
	}
	return rules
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

func load(path string) ([]Rule, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f ruleFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var out []Rule
	for gi := range f.Groups {
		rules, err := f.alerts(gi)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, rules...)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no alerting rule", path)
	}
	return out, nil
}

// alerts returns group gi's alerting rules, refusing a group with no name
// and a rule with no expr or not exactly one of alert and record.
func (f *ruleFile) alerts(gi int) ([]Rule, error) {
	g := &f.Groups[gi]
	if g.Name == "" {
		return nil, fmt.Errorf("groups[%d]: no name", gi)
	}
	var out []Rule
	for ri, r := range g.Rules {
		if (r.Alert == "") == (r.Record == "") || r.Expr == "" {
			return nil, fmt.Errorf("group %s rules[%d]: a rule needs an expr and exactly one of alert and record", g.Name, ri)
		}
		if r.Alert != "" {
			out = append(out, Rule{Group: g.Name, Alert: r.Alert, Expr: r.Expr, For: r.For, Labels: r.Labels, Annotations: r.Annotations})
		}
	}
	return out, nil
}

// checkReleased holds the file's alert names to released: every alert in
// the file maps to "", and every other key to an alert in the file or to
// "removed: " and its reason.
func checkReleased(file string, alerts []string, released map[string]string) []string {
	var out []string
	inFile := make(map[string]bool, len(alerts))
	for _, a := range alerts {
		inFile[a] = true
		v, ok := released[a]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s: alert %s is not in Released", file, a))
		case v != "":
			out = append(out, fmt.Sprintf("%s: alert %s is in the file but Released maps it to %q", file, a, v))
		}
	}
	for _, name := range sortedKeys(released) {
		v := released[name]
		if inFile[name] {
			continue
		}
		reason, removed := strings.CutPrefix(v, removedPrefix)
		switch {
		case v == "":
			out = append(out, fmt.Sprintf("%s: Released lists %s as shipped but the file has no such alert", file, name))
		case removed && strings.TrimSpace(reason) != "":
		case removed:
			out = append(out, fmt.Sprintf("%s: Released gives %s no removal reason", file, name))
		case !inFile[v]:
			out = append(out, fmt.Sprintf("%s: Released maps %s to %s, which is not an alert in the file", file, name, v))
		}
	}
	return out
}

const removedPrefix = "removed: "
