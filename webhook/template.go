package webhook

import (
	"cmp"
	"encoding/json/jsontext"
	"slices"
	"strings"
)

// FieldKind says what a field holds and how a page shows it.
type FieldKind string

// The kinds of field. A pairs field holds one "name: value" a line.
const (
	KindLine    FieldKind = "line"
	KindText    FieldKind = "text"
	KindNumber  FieldKind = "number"
	KindAddress FieldKind = "address"
	KindSecret  FieldKind = "secret"
	KindChoice  FieldKind = "choice"
	// KindPairs is the query and the headers of an open template.
	KindPairs FieldKind = "pairs"
)

// Sealed reports whether a value of this kind is stored sealed and never shown
// again. An address counts, because most services put the key into it.
func (k FieldKind) Sealed() bool {
	return k == KindAddress || k == KindSecret || k == KindPairs
}

// inFile reports whether a file may have a field of this kind.
func (k FieldKind) inFile() bool {
	switch k {
	case KindLine, KindText, KindNumber, KindAddress, KindSecret, KindChoice:
		return true
	default:
		return false
	}
}

// Choice is one value of a choice field, with the word a person reads.
type Choice struct {
	Value, Name string
}

// Field is one thing a person fills in.
type Field struct {
	// ID never changes once a template is out: stored values hang on it.
	ID   string
	Kind FieldKind
	// Name, Help and Example are plain text for the page.
	Name, Help, Example string
	// Value is what the field holds until somebody types something else.
	Value   string
	Choices []Choice
	// Needed refuses an empty value.
	Needed bool
}

// Template is one service. The zero value sends nothing.
type Template struct {
	req    *request
	levels map[string]map[string]jsontext.Value
	fields []Field
	marks  markup
	// ID is the file's name without its ending, or that and ":open" for one that
	// [Template.Opened] made.
	ID string
	// Name, Help and Link are for the page: Link is an https address of the
	// service's own page, or empty.
	Name, Help, Link string
	// Own reports that the file lies in the folder of whoever runs the app, and did not come
	// with it.
	Own bool
	// open says that the parts of the request are fields too.
	open bool
}

// Fields returns what a person fills in, in the order a page shows it.
func (t *Template) Fields() []Field {
	out := slices.Clone(t.fields)
	for i := range out {
		out[i].Choices = slices.Clone(out[i].Choices)
	}
	return out
}

func (t *Template) field(id string) (Field, bool) {
	i := slices.IndexFunc(t.fields, func(f Field) bool { return f.ID == id })
	if i < 0 {
		return Field{}, false
	}
	return t.fields[i], true
}

const (
	openSuffix = ":open"
	genericID  = "generic"
)

// Opened is the same template with every part of its request as a field, for a
// person who wants to change more than it shows. Until they do, it sends the
// same. The values of t fit it as they are, and [Templates.Get] knows its ID. A
// template that is open already is returned as it is, with the ID it had.
func (t *Template) Opened() Template {
	out := *t
	if t.open || t.req == nil {
		return out
	}
	out.ID += openSuffix
	out.open = true
	out.fields = slices.Concat(t.fields, partFields(t.req))
	return out
}

// Templates are the services a person can choose from. It never changes; call
// [Load] again to see new files.
type Templates struct {
	byID map[string]*Template
}

// All returns every template, the generic one first and the others by name.
func (t *Templates) All() []Template {
	out := make([]Template, 0, len(t.byID))
	for _, x := range t.byID {
		out = append(out, *x)
	}
	slices.SortFunc(out, func(a, b Template) int {
		if (a.ID == genericID) != (b.ID == genericID) {
			if a.ID == genericID {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.ID, b.ID))
	})
	return out
}

// Get returns the template stored under id, also under the ID [Template.Opened]
// gave.
func (t *Templates) Get(id string) (Template, bool) {
	name, open := strings.CutSuffix(id, openSuffix)
	x, ok := t.byID[name]
	if !ok {
		return Template{}, false
	}
	if open {
		return x.Opened(), true
	}
	return *x, true
}
