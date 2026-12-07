// Package gen turns gitleaks' config/gitleaks.toml into secretscan's
// rules_gen.go. It is a module of its own, so its TOML parser stays out of
// every secretscan importer's module graph.
package gen

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/format"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// Pin names the gitleaks release a config file came from.
type Pin struct {
	Tag    string // the release tag, such as v8.30.1
	Commit string // the tag's full commit id
}

// Rule is one content rule as secretscan keeps it.
type Rule struct {
	ID          string
	Regex       string
	Keywords    []string // lowercased
	Allowlists  []Allowlist
	Entropy     float64
	SecretGroup int
}

// Allowlist is the part of a gitleaks allowlist a pathless string can hold.
type Allowlist struct {
	Target    string // "" for the secret, "match" or "line"
	Regexes   []string
	Stopwords []string // lowercased
}

// Table is a parsed config file: its rules in match order, every rule not
// naming generic first, in file order, then those that do.
type Table struct {
	Pin
	MinVersion string
	SHA256     string
	Global     *Allowlist
	Rules      []Rule
	Dropped    []string // ids of the rules that need a path
}

type fileConfig struct {
	Title      string         `toml:"title"`
	MinVersion string         `toml:"minVersion"`
	Allowlist  *fileAllowlist `toml:"allowlist"`
	Rules      []fileRule     `toml:"rules"`
}

type fileRule struct {
	ID          string          `toml:"id"`
	Description string          `toml:"description"`
	Regex       string          `toml:"regex"`
	Path        string          `toml:"path"`
	Keywords    []string        `toml:"keywords"`
	Tags        []string        `toml:"tags"`
	Allowlists  []fileAllowlist `toml:"allowlists"`
	SecretGroup int             `toml:"secretGroup"`
	Entropy     float64         `toml:"entropy"`
}

type fileAllowlist struct {
	Description string   `toml:"description"`
	Condition   string   `toml:"condition"`
	RegexTarget string   `toml:"regexTarget"`
	Regexes     []string `toml:"regexes"`
	Paths       []string `toml:"paths"`
	Commits     []string `toml:"commits"`
	Stopwords   []string `toml:"stopwords"`
}

// minVersionShape and idShape are the single-line forms Parse accepts for
// the two upstream fields rules_gen.go's header repeats in comments, so no
// upstream value can start a new line there, such as a //go: directive.
var (
	minVersionShape = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
	idShape         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// Parse reads a gitleaks config file. It refuses a key it does not know, an
// AND allowlist naming no path or commit, a regex Go's regexp does not
// compile, and a minVersion or rule id outside its single-line form, so a
// new rule class waits for a change to this package.
func Parse(pin Pin, data []byte) (Table, error) {
	var c fileConfig
	md, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&c)
	if err != nil {
		return Table{}, err
	}
	if keys := md.Undecoded(); len(keys) > 0 {
		names := make([]string, len(keys))
		for i, k := range keys {
			names[i] = k.String()
		}
		return Table{}, fmt.Errorf("unknown keys: %s", strings.Join(names, ", "))
	}
	if c.MinVersion != "" && !minVersionShape.MatchString(c.MinVersion) {
		return Table{}, fmt.Errorf("minVersion %q: want v<major>.<minor>.<patch>", c.MinVersion)
	}
	sum := sha256.Sum256(data)
	t := Table{Pin: pin, MinVersion: c.MinVersion, SHA256: hex.EncodeToString(sum[:])}
	if c.Allowlist != nil {
		if t.Global, err = allowlist(c.Allowlist); err != nil {
			return Table{}, fmt.Errorf("global allowlist: %w", err)
		}
	}
	if t.Rules, t.Dropped, err = ruleTable(c.Rules); err != nil {
		return Table{}, err
	}
	return t, nil
}

// ruleTable returns the content rules in match order and the ids of the
// rules dropped for naming a path.
func ruleTable(file []fileRule) (rules []Rule, dropped []string, err error) {
	var specific, generic []Rule
	seen := make(map[string]bool, len(file))
	for i := range file {
		fr := &file[i]
		if !idShape.MatchString(fr.ID) {
			return nil, nil, fmt.Errorf("rule id %q: want letters, digits, '.', '_' or '-'", fr.ID)
		}
		if seen[fr.ID] {
			return nil, nil, fmt.Errorf("rule %q appears twice", fr.ID)
		}
		seen[fr.ID] = true
		if fr.Path != "" {
			dropped = append(dropped, fr.ID)
			continue
		}
		r, err := rule(fr)
		if err != nil {
			return nil, nil, fmt.Errorf("rule %q: %w", fr.ID, err)
		}
		if isGeneric(r.ID) {
			generic = append(generic, r)
		} else {
			specific = append(specific, r)
		}
	}
	return slices.Concat(specific, generic), dropped, nil
}

func isGeneric(id string) bool { return strings.Contains(id, "generic") }

func rule(fr *fileRule) (Rule, error) {
	if fr.Regex == "" {
		return Rule{}, errors.New("no regex and no path")
	}
	re, err := regexp.Compile(fr.Regex)
	if err != nil {
		return Rule{}, err
	}
	if fr.SecretGroup < 0 || fr.SecretGroup > re.NumSubexp() {
		return Rule{}, fmt.Errorf("secretGroup %d, but the regex has %d groups", fr.SecretGroup, re.NumSubexp())
	}
	r := Rule{ID: fr.ID, Regex: fr.Regex, Entropy: fr.Entropy, SecretGroup: fr.SecretGroup}
	for _, k := range fr.Keywords {
		r.Keywords = append(r.Keywords, strings.ToLower(k))
	}
	for i := range fr.Allowlists {
		a, err := allowlist(&fr.Allowlists[i])
		if err != nil {
			return Rule{}, err
		}
		if a != nil {
			r.Allowlists = append(r.Allowlists, *a)
		}
	}
	return r, nil
}

// allowlist returns nil for an allowlist that never holds on a pathless
// string, as upstream's checkFindingAllowed decides it (detect/detect.go).
func allowlist(fa *fileAllowlist) (*Allowlist, error) {
	a := Allowlist{Regexes: fa.Regexes}
	switch fa.RegexTarget {
	case "", "secret":
	case "match", "line":
		a.Target = fa.RegexTarget
	default:
		return nil, fmt.Errorf("unknown regexTarget %q", fa.RegexTarget)
	}
	for _, s := range fa.Regexes {
		if _, err := regexp.Compile(s); err != nil {
			return nil, fmt.Errorf("allowlist regex: %w", err)
		}
	}
	for _, w := range fa.Stopwords {
		a.Stopwords = append(a.Stopwords, strings.ToLower(w))
	}
	switch strings.ToUpper(fa.Condition) {
	case "", "OR", "||":
		if len(a.Regexes) == 0 && len(a.Stopwords) == 0 {
			return nil, nil
		}
		return &a, nil
	case "AND", "&&":
		if len(fa.Paths) == 0 && len(fa.Commits) == 0 {
			return nil, errors.New("an AND allowlist naming no path or commit")
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("unknown allowlist condition %q", fa.Condition)
	}
}

// pinLine is rules_gen.go's version record, which ReadPin reads back.
var pinLine = regexp.MustCompile(`(?m)^// gitleaks (v\S+), commit ([0-9a-f]{40}), config/gitleaks\.toml$`)

// ReadPin returns the pin recorded in a rules_gen.go Render wrote.
func ReadPin(rulesGo []byte) (Pin, error) {
	m := pinLine.FindSubmatch(rulesGo)
	if m == nil {
		return Pin{}, errors.New("rules_gen.go records no gitleaks pin")
	}
	return Pin{Tag: string(m[1]), Commit: string(m[2])}, nil
}

// allow keeps cplieger/ci's repository scan from flagging a rule string,
// many of which match their own rule.
const allow = " // gitleaks:allow\n"

// Render returns t as secretscan's rules_gen.go.
func Render(t *Table) ([]byte, error) {
	w := writer{shapes: shapes(t)}
	b := &w.b
	b.WriteString("// Code generated by go run ./refresh in secretscan/internal/gen; DO NOT EDIT.\n\n")
	fmt.Fprintf(b, "// gitleaks %s, commit %s, config/gitleaks.toml\n", oneLine(t.Tag), oneLine(t.Commit))
	fmt.Fprintf(b, "// minVersion %s, SHA-256 %s\n", oneLine(t.MinVersion), oneLine(t.SHA256))
	fmt.Fprintf(b, "// Dropped for naming a path: %s.\n\n", oneLine(strings.Join(t.Dropped, ", ")))
	b.WriteString("package secretscan\n\n")
	b.WriteString("var globalAllowlist = []allowlist{\n")
	if t.Global != nil {
		w.allowlist(*t.Global)
	}
	b.WriteString("}\n\n")
	b.WriteString("// rules is in match order: specific rules in file order, then generic ones.\n")
	b.WriteString("var rules = []rule{\n")
	for i := range t.Rules {
		w.rule(&t.Rules[i])
	}
	b.WriteString("}\n")
	return format.Source([]byte(b.String()))
}

// oneLine escapes s as the inside of a Go string literal, so a header
// comment holds it on one physical line whatever a caller's Table holds.
func oneLine(s string) string {
	q := strconv.Quote(s)
	return q[1 : len(q)-1]
}

// shapes returns the regexes of t's provider rules, every rule not naming
// generic. Parse has compiled each one already.
func shapes(t *Table) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, r := range t.Rules {
		if !isGeneric(r.ID) {
			out = append(out, regexp.MustCompile(r.Regex))
		}
	}
	return out
}

type writer struct {
	b      strings.Builder
	shapes []*regexp.Regexp
}

func (w *writer) rule(r *Rule) {
	b := &w.b
	b.WriteString("{\n")
	fmt.Fprintf(b, "id: %q,\n", r.ID)
	b.WriteString("regex: " + w.literal(r.Regex) + "," + allow)
	w.strings("keywords", r.Keywords)
	if r.Entropy != 0 {
		fmt.Fprintf(b, "entropy: %s,\n", strconv.FormatFloat(r.Entropy, 'g', -1, 64))
	}
	if r.SecretGroup != 0 {
		fmt.Fprintf(b, "secretGroup: %d,\n", r.SecretGroup)
	}
	if len(r.Allowlists) > 0 {
		b.WriteString("allowlists: []allowlist{\n")
		for _, a := range r.Allowlists {
			w.allowlist(a)
		}
		b.WriteString("},\n")
	}
	b.WriteString("},\n")
}

func (w *writer) strings(field string, list []string) {
	if len(list) == 0 {
		return
	}
	w.b.WriteString(field + ": []string{\n")
	for _, s := range list {
		w.b.WriteString(w.literal(s) + "," + allow)
	}
	w.b.WriteString("},\n")
}

func (w *writer) allowlist(a Allowlist) {
	w.b.WriteString("{\n")
	if a.Target != "" {
		fmt.Fprintf(&w.b, "target: %q,\n", a.Target)
	}
	w.strings("regexes", a.Regexes)
	w.strings("stopwords", a.Stopwords)
	w.b.WriteString("},\n")
}

// literal returns s as a Go string expression. A string a provider rule
// matches, such as an allowlisted sample key, becomes a concatenation whose
// parts none matches: secret scanning on a public repository reads neither
// gitleaks:allow nor a path exclusion.
func (w *writer) literal(s string) string {
	parts := split(s, w.shapes)
	for i, p := range parts {
		if strconv.CanBackquote(p) {
			parts[i] = "`" + p + "`"
		} else {
			parts[i] = strconv.Quote(p)
		}
	}
	return strings.Join(parts, " + ")
}

// split cuts s at cut points until no part holds a match longer than one
// rune.
func split(s string, shapes []*regexp.Regexp) []string {
	if mid := cut(s, shapes); mid > 0 {
		return append(split(s[:mid], shapes), split(s[mid:], shapes)...)
	}
	return []string{s}
}

// cut returns a rune boundary inside a match of a shape in one of
// delimited(s), or 0 when every match is one rune long.
func cut(s string, shapes []*regexp.Regexp) int {
	texts := delimited(s)
	for _, re := range shapes {
		for _, text := range texts {
			for _, loc := range re.FindAllStringIndex(text, -1) {
				mid := loc[0] + (loc[1]-loc[0])/2
				for mid > loc[0] && !utf8.RuneStart(s[mid]) {
					mid--
				}
				if mid > loc[0] {
					return mid
				}
			}
		}
	}
	return 0
}

// regexSyntax matches the syntax an allowlist regex can wrap a sample in: a
// flag group, an escape and each metacharacter. keepDot is regexSyntax
// without a bare '.', which some tokens hold, such as sendgrid's "SG.".
var (
	regexSyntax = regexp.MustCompile(`\(\?[A-Za-z]*[:)]|\\x[0-9A-Fa-f]{2}|\\.|[$()*+.?\[\\\]^{|}]`)
	keepDot     = regexp.MustCompile(`\(\?[A-Za-z]*[:)]|\\x[0-9A-Fa-f]{2}|\\.|[$()*+?\[\\\]^{|}]`)
)

// delimited returns s, then s with its regex syntax blanked byte for byte,
// then the same keeping a bare dot. A provider rule that wants a delimiter
// around a token, such as gcp-api-key's, then matches a sample an allowlist
// anchors as ^sample$ in one of them, and every offset into each is an
// offset into s.
func delimited(s string) []string {
	blank := func(m string) string { return strings.Repeat(" ", len(m)) }
	return []string{s, regexSyntax.ReplaceAllStringFunc(s, blank), keepDot.ReplaceAllStringFunc(s, blank)}
}

// Exposes returns the id of the first provider rule of t that matches one of
// delimited(b), or "" when none does. Secret scanning on a public repository
// reads committed bytes and honours no gitleaks:allow, so a generated file
// must expose nothing.
func (t *Table) Exposes(b []byte) string {
	texts := delimited(string(b))
	for _, r := range t.Rules {
		if isGeneric(r.ID) {
			continue
		}
		re := regexp.MustCompile(r.Regex)
		if slices.ContainsFunc(texts, re.MatchString) {
			return r.ID
		}
	}
	return ""
}

// Compress returns data in the gzip form pinned/gitleaks.toml.gz commits it
// in, which keeps the upstream file's sample keys out of the repository's
// plain text.
func Compress(data []byte) ([]byte, error) {
	var b bytes.Buffer
	zw, err := gzip.NewWriterLevel(&b, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Decompress returns the config file a Compress result holds.
func Decompress(gz []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(zr)
	if err != nil {
		return nil, err
	}
	return data, zr.Close()
}

// IDs returns the id of each rule in t.
func (t *Table) IDs() []string {
	ids := make([]string, len(t.Rules))
	for i, r := range t.Rules {
		ids[i] = r.ID
	}
	slices.Sort(ids)
	return ids
}
