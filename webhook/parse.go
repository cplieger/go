package webhook

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// fileVersion is the form of a template file.
const fileVersion = 1

const (
	maxFields = 20
	maxPairs  = 20
)

// file is a template as it is written.
type file struct {
	Levels  map[string]map[string]jsontext.Value `json:"levels"`
	Name    string                               `json:"name"`
	Help    string                               `json:"help"`
	Link    string                               `json:"link"`
	Markup  markup                               `json:"markup"`
	Fields  []fileField                          `json:"fields"`
	Request fileRequest                          `json:"request"`
	Version int                                  `json:"version"`
	Open    bool                                 `json:"open"`
}

type fileField struct {
	ID      string           `json:"id"`
	Kind    FieldKind        `json:"kind"`
	Name    string           `json:"name"`
	Help    string           `json:"help"`
	Example string           `json:"example"`
	Value   string           `json:"value"`
	Choices []jsontext.Value `json:"choices"`
	Needed  bool             `json:"needed"`
}

type fileRequest struct {
	Limits  map[string]limit `json:"limits"`
	Query   lineList         `json:"query"`
	Headers lineList         `json:"headers"`
	Method  string           `json:"method"`
	Address string           `json:"address"`
	Format  string           `json:"format"`
	Body    jsontext.Value   `json:"body"`
}

// fault is one thing wrong with a file and its place there.
type fault struct {
	at  string
	why ProblemReason
}

var (
	idPattern   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	fileAddress = regexp.MustCompile(`^https://[a-z0-9.-]+(:\d+)?(/|$)`)
)

// parseTemplate reads one file. The caller sets ID and Own.
func parseTemplate(b []byte) (*Template, *fault) {
	var f file
	if err := json.Unmarshal(b, &f, json.RejectUnknownMembers(true)); err != nil {
		return nil, jsonFault(err)
	}
	if f.Version != fileVersion {
		return nil, &fault{"/version", ProblemVersion}
	}
	if strings.TrimSpace(f.Name) == "" {
		return nil, &fault{"/name", ProblemMissing}
	}
	if f.Markup == "" {
		f.Markup = markupNone
	}
	if !f.Markup.valid() {
		return nil, &fault{"/markup", ProblemValue}
	}
	if f.Link != "" && !isPage(f.Link) {
		return nil, &fault{"/link", ProblemValue}
	}
	t := &Template{Name: f.Name, Help: f.Help, Link: f.Link, marks: f.Markup, levels: f.Levels}
	if bad := t.addFields(f.Fields); bad != nil {
		return nil, bad
	}
	if bad := checkLevels(f.Levels); bad != nil {
		return nil, bad
	}
	if bad := t.parseRequest(&f.Request); bad != nil {
		return nil, bad
	}
	if f.Open {
		t.open = true
		t.fields = append(t.fields, partFields(t.req)...)
	}
	return t, nil
}

// jsonFault names the place of a fault in the JSON itself.
func jsonFault(err error) *fault {
	if e, ok := errors.AsType[*json.SemanticError](err); ok {
		if errors.Is(err, json.ErrUnknownName) {
			return &fault{line(string(e.JSONPointer)), ProblemUnknownKey}
		}
		return &fault{line(string(e.JSONPointer)), ProblemValue}
	}
	if e, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		return &fault{line(string(e.JSONPointer)), ProblemMalformed}
	}
	return &fault{"", ProblemMalformed}
}

func isPage(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == secure && u.Host != "" && u.User == nil
}

func (t *Template) addFields(in []fileField) *fault {
	if len(in) > maxFields {
		return &fault{"/fields", ProblemTooMany}
	}
	for i := range in {
		f := &in[i]
		at := "/fields/" + strconv.Itoa(i)
		_, twice := t.field(f.ID)
		if twice || !idPattern.MatchString(f.ID) || slices.Contains(partIDs, f.ID) {
			return &fault{at + "/id", ProblemValue}
		}
		if !f.Kind.inFile() {
			return &fault{at + "/kind", ProblemValue}
		}
		if strings.TrimSpace(f.Name) == "" {
			return &fault{at + "/name", ProblemMissing}
		}
		choices, bad := parseChoices(f, at)
		if bad != nil {
			return bad
		}
		x := Field{
			ID: f.ID, Kind: f.Kind, Name: f.Name, Help: f.Help, Example: f.Example,
			Value: f.Value, Choices: choices, Needed: f.Needed,
		}
		if x.Value != "" && t.checkField(x, x.Value) != "" {
			return &fault{at + "/value", ProblemValue}
		}
		t.fields = append(t.fields, x)
	}
	return nil
}

// parseChoices reads each choice, a value or a value with its word.
func parseChoices(f *fileField, at string) ([]Choice, *fault) {
	if (f.Kind == KindChoice) != (len(f.Choices) > 0) {
		return nil, &fault{at + "/choices", ProblemValue}
	}
	var out []Choice
	for i, raw := range f.Choices {
		c, ok := readChoice(raw)
		if !ok || slices.ContainsFunc(out, func(x Choice) bool { return x.Value == c.Value }) {
			return nil, &fault{at + "/choices/" + strconv.Itoa(i), ProblemValue}
		}
		out = append(out, c)
	}
	if len(out) > 0 && !slices.ContainsFunc(out, func(x Choice) bool { return x.Value == f.Value }) {
		return nil, &fault{at + "/value", ProblemValue}
	}
	return out, nil
}

func readChoice(raw jsontext.Value) (Choice, bool) {
	var v struct {
		Value string `json:"value"`
		Name  string `json:"name"`
	}
	if raw.Kind() == '"' {
		err := json.Unmarshal(raw, &v.Value)
		return Choice{v.Value, v.Value}, err == nil
	}
	err := json.Unmarshal(raw, &v, json.RejectUnknownMembers(true))
	return Choice(v), err == nil && v.Name != ""
}

// checkLevels wants a value for each level and for "over", so that no message
// finds a gap.
func checkLevels(levels map[string]map[string]jsontext.Value) *fault {
	for name, by := range levels {
		if !idPattern.MatchString(name) {
			return &fault{"/levels", ProblemValue}
		}
		for _, k := range levelKeys {
			v, ok := by[k]
			if !ok {
				return &fault{"/levels/" + name + "/" + k, ProblemMissing}
			}
			if v.Kind() != '"' && v.Kind() != '0' {
				return &fault{"/levels/" + name + "/" + k, ProblemValue}
			}
		}
		if len(by) != len(levelKeys) {
			return &fault{"/levels/" + name, ProblemUnknownKey}
		}
	}
	return nil
}
