package settingsapi

import (
	"context"
	"reflect"
	"slices"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore/settings"
)

// View is a section as its calls answer it.
type View[T any] struct {
	// Value is what the app works with now. A field that has another type in this
	// version stands there with its default, and Invalid names it.
	Value T `json:"value"`
	// Tag comes back with a save, in If-Match. There is one before the first save too.
	Tag string `json:"tag"`
	// Secrets says of each secret how it is, never what it is.
	Secrets map[string]SecretState `json:"secrets"`
	// Saved is left out before the first save.
	Saved *Saved `json:"saved,omitempty"`
	// Offered is what a backup or a file says of a section that belongs to this
	// installation. It has no effect until a person saves it.
	Offered *T `json:"offered,omitempty"`
	// Invalid is what this version no longer takes of what is stored. It has to be
	// put right with the next save where it is the field's type that refuses it.
	Invalid []Fault `json:"invalid,omitempty"`
}

// Saved is when a section was saved last, and by whom.
type Saved struct {
	At time.Time `json:"at"`
	By string    `json:"by"`
}

// Fault is one field that is wrong, by its path in what the section's calls take
// and answer, such as value.port.
type Fault struct {
	Range *httpwire.EnvelopeRange `json:"range,omitempty"`
	Path  string                  `json:"path"`
	Code  errcode.Code            `json:"code"`
}

// SecretState is how a secret is.
type SecretState string

// Values are the three states: none was given, it is there and opens, and one
// was given that a person has to type again.
func (SecretState) Values() []string {
	return []string{string(settings.NotSet), string(settings.Usable), string(settings.Again)}
}

// Save is a section as a save sends it, whole. S is a struct with one
// [httpwire.Secret] for each secret of the section, or [NoSecrets].
type Save[T, S any] struct {
	Value T `json:"value"`
	// Secrets are the ones to change. One that is left out or empty stays.
	Secrets S `json:"secrets,omitzero"`
	// Clear names the secrets to remove.
	Clear []SecretName `json:"clear,omitempty"`
}

// SecretName names a secret of a section.
type SecretName string

// Bytes bounds a name.
func (SecretName) Bytes() (lo, hi int) { return 1, 64 }

// NoSecrets is the S of a section that has none.
type NoSecrets struct{}

// ViewOf is st as a call answers it.
func ViewOf[T any](st settings.Stored[T]) View[T] { //nolint:gocritic // the store gives it by value
	v := View[T]{Value: st.Value, Tag: st.Tag, Secrets: map[string]SecretState{}, Offered: st.Offered, Saved: savedOf(st.At, st.Who)}
	for name, state := range st.Secrets {
		v.Secrets[name] = SecretState(state)
	}
	for _, f := range invalid(st.Value, st.Invalid) {
		f.Path = inValue(isForm(reflect.TypeFor[T]()), f.Path)
		v.Invalid = append(v.Invalid, faultOf(f))
	}
	return v
}

func faultOf(f errcode.Field) Fault {
	x := Fault{Path: f.Path, Code: f.Code}
	if f.Range != nil {
		x.Range = &httpwire.EnvelopeRange{Min: f.Range.Min, Max: f.Range.Max, Of: f.Range.Of}
	}
	return x
}

// invalid is found, what the store holds against v, and what v's types do, which
// the store does not ask.
func invalid[T any](v T, found errcode.FieldErrors) errcode.FieldErrors {
	all := slices.Clone(found)
	refused, _ := httpwire.FieldsRefused(v) // it is written as JSON in the answer too, which says what is wrong
	for _, f := range refused {
		if !slices.ContainsFunc(all, func(o errcode.Field) bool { return o.Path == f.Path }) {
			all = append(all, f)
		}
	}
	return all
}

func savedOf(at time.Time, by string) *Saved {
	if at.IsZero() {
		return nil
	}
	return &Saved{At: at, By: by}
}

// Input is b as the store takes it, for a call of the app's own that saves or
// tries a section. tag is the call's IfMatch. The mark by which the store knows
// a repeat is ctx's.
func (b Save[T, S]) Input(ctx context.Context, tag string) settings.Input[T] {
	in := settings.Input[T]{Tag: tag, Mark: httpwire.Attempt(ctx), Value: b.Value, Secrets: map[string]settings.SecretChange{}}
	for _, name := range b.Clear {
		in.Secrets[string(name)] = settings.Clear()
	}
	v := reflect.ValueOf(b.Secrets)
	for i := range v.NumField() {
		if text := secretText(v.Field(i)); text != "" {
			in.Secrets[memberName(v.Type().Field(i))] = settings.Replace(masked.NewSecret(text))
		}
	}
	return in
}

// secretText is the text of v, an httpwire.Secret or a type that embeds one.
func secretText(v reflect.Value) string {
	s, is := reflect.TypeAssert[interface{ Reveal() string }](v)
	if !is {
		return ""
	}
	return s.Reveal()
}
