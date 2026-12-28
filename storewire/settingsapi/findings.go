package settingsapi

import (
	"slices"

	"github.com/cplieger/go/errcode"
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
	// quiet drops the warnings: an import has nobody who reads them.
	quiet bool
}

func inValue(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = settings.Join(valueMember, p)
	}
	return out
}

// Refuse refuses what stands at path. restsOn names every field the finding
// rests on, path itself among them where it does: when none of them has changed
// it was there before, and it only warns. One that names nothing always stands.
func (f *Findings) Refuse(path string, code errcode.Code, restsOn ...string) {
	f.of.Refuse(settings.Join(valueMember, path), code, inValue(restsOn)...)
}

// RefuseRange refuses what stands at path for being outside of limit.
func (f *Findings) RefuseRange(path string, limit errcode.Range, restsOn ...string) {
	f.of.RefuseRange(settings.Join(valueMember, path), limit, inValue(restsOn)...)
}

// Close closes value at path, or of the entries where path is a list, so that
// nobody chooses it. Where it was sent it is refused.
func (f *Findings) Close(path string, value any, code errcode.Code, restsOn ...string) {
	f.of.Close(settings.Join(valueMember, path), value, code, inValue(restsOn)...)
}

// Warn warns of something that stops no save. code is one of the section's
// Warns.
func (f *Findings) Warn(code errcode.Code) {
	if !f.quiet {
		f.of.Warn(code)
	}
}

// Secret is how a secret is after the save.
func (f *Findings) Secret(name string) settings.SecretState { return f.secrets[name] }

// RefuseSecret refuses at a secret, such as one that is missing beside a user
// name. restsOn names the fields of the values the finding rests on. A change of
// the secret itself counts as well.
func (f *Findings) RefuseSecret(name string, code errcode.Code, restsOn ...string) {
	at := secretsMember + "." + name
	f.of.Refuse(at, code, append(inValue(restsOn), at, clearMember)...)
}

// store takes over what the section's own Check, or the store itself, says of a
// save. It has judged already what was there before.
func (f *Findings) store(bad errcode.FieldErrors) {
	for _, x := range bad {
		at := settings.Join(valueMember, x.Path)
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
