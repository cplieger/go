package settingsapi

import (
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore/settings"
)

// The members of a [Save], which a path of a request begins with.
const (
	valueMember   = "value"
	secretsMember = "secrets"
	clearMember   = "clear"
)

// Findings is what a rule has against a section. Its paths stand inside the
// section's values, as in the section's own Check: "retry.times",
// "[medium].memory".
type Findings struct {
	of      *httpwire.Findings
	secrets map[string]settings.SecretState
	// typed are the secrets that the request changes or removes.
	typed []string
	// file is set for an import, and for its check: it can bring no secret along, so what a
	// person has to type its answer names. An import has nobody who reads a warning, and the
	// check of it takes those of the rule out of warned.
	file   bool
	warned []httpwire.CheckedWarning
	// form is set where the values are a map[string]any, whose outermost keys the
	// store calls fields.
	form bool
}

// inValue is path, a field of a section as the store names it, in the body of a
// call.
func inValue(form bool, path string) string {
	if !form || path == "" || path[0] == '[' {
		return settings.Join(valueMember, path)
	}
	name, rest := path, ""
	if i := strings.IndexAny(path, ".["); i >= 0 {
		name, rest = path[:i], path[i:]
	}
	return valueMember + "[" + name + "]" + rest
}

// isForm reports whether t is a form that is only known while the app runs.
func isForm(t reflect.Type) bool {
	return t.Kind() == reflect.Map && t.Elem().Kind() == reflect.Interface
}

func (f *Findings) at(path string) string { return inValue(f.form, path) }

func (f *Findings) all(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = f.at(p)
	}
	return out
}

// Refuse refuses what stands at path. restsOn names every field the finding
// rests on, path itself among them where it does: when none of them has changed
// it was there before, and it only warns. One that names nothing always stands.
func (f *Findings) Refuse(path string, code errcode.Code, restsOn ...string) {
	f.of.Refuse(f.at(path), code, f.all(restsOn)...)
}

// RefuseRange refuses what stands at path for being outside of limit.
func (f *Findings) RefuseRange(path string, limit errcode.Range, restsOn ...string) {
	f.of.RefuseRange(f.at(path), limit, f.all(restsOn)...)
}

// Close closes value at path, or of the entries where path is a list, so that
// nobody chooses it. Where it was sent it is refused.
func (f *Findings) Close(path string, value any, code errcode.Code, restsOn ...string) {
	f.of.Close(f.at(path), value, code, f.all(restsOn)...)
}

// Warn warns of something that stops no save. code is one of the section's
// Warns.
func (f *Findings) Warn(code errcode.Code) {
	if f.file {
		f.warned = append(f.warned, httpwire.CheckedWarning{Code: code})
		return
	}
	f.of.Warn(code)
}

// WarnCount is Warn of something that concerns n things, such as the passkeys
// that stop working. None is no warning.
func (f *Findings) WarnCount(code errcode.Code, n int) {
	if !f.file {
		f.of.WarnCount(code, n)
	} else if n > 0 {
		f.warned = append(f.warned, httpwire.CheckedWarning{Code: code, Count: Loss{Count: n}.count()})
	}
}

// Secret is how a secret is after the save.
func (f *Findings) Secret(name string) settings.SecretState { return f.secrets[name] }

// RefuseSecret refuses at a secret, such as one that is missing beside a user
// name. restsOn names the fields of the values the finding rests on. It always
// stands where the request changes that secret itself. An import is never
// refused at a secret, since a file has none.
func (f *Findings) RefuseSecret(name string, code errcode.Code, restsOn ...string) {
	at := secretsMember + "." + name
	switch {
	case f.file:
	case slices.Contains(f.typed, name):
		f.of.Refuse(at, code)
	default:
		f.of.Refuse(at, code, append(f.all(restsOn), at)...)
	}
}

// store takes over what the section's own Check, or the store itself, says of a
// save. It has judged already what was there before.
func (f *Findings) store(bad errcode.FieldErrors) {
	for _, x := range bad {
		at := f.at(x.Path)
		if name, is := cutSecret(x.Path); is && f.has(name) {
			at = x.Path
		}
		if x.Range != nil {
			f.of.RefuseRange(at, *x.Range)
			continue
		}
		f.of.Refuse(at, x.Code)
	}
}

func (f *Findings) has(name string) bool {
	_, is := f.secrets[name]
	return is
}

// cleared refuses the names in clear that are none of the section's, and those
// whose secret is sent as well.
func (f *Findings) cleared(names []SecretName, sent []string) {
	for i, name := range names {
		switch {
		case !f.has(string(name)):
			f.of.Refuse(entry(clearMember, i), errcode.FieldUnknown)
		case slices.Contains(sent, string(name)):
			f.of.Refuse(entry(clearMember, i), errcode.FieldDuplicate)
		}
	}
}
