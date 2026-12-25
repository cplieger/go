// Package settings brings an app's settings into its API: for each section a
// call to read, to save and to try it, and for all together the list of
// sections with their fields, the history, export and import. What a field is
// stands once, in the section's Go type.
package settings

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/settings"
	"github.com/cplieger/go/api"
	"github.com/cplieger/go/parts/copies"
)

// Kind is the kind of change told after a save; the id is the section.
const Kind = "settings"

// FieldCodes are the words for a faulty setting that api does not have. Put
// them into the app's Config.FieldCodes.
var FieldCodes = map[string]string{
	"fixed":         "It is set where the app is started and cannot be changed here.",
	"secret_needed": "Send the secret again: it belonged to another address.",
}

// Config is what the calls need.
type Config struct {
	All *settings.Settings
	DB  *bolttable.DB
	// Changes, when set, tells open pages which section was saved here. What
	// the app saves by itself it tells itself.
	Changes *api.Changes
	// By is written into the history; nil is the caller's name.
	By func(context.Context) string
	// Copies, when set, adds the call that brings back the settings alone from
	// a copy. It is what the app gives copies.Calls, with the same DB.
	Copies *copies.Config
}

// Now is a section as it stands.
type Now[T any] struct {
	Value T `json:"value"`
	// When it was saved last, left out until somebody has.
	At time.Time `json:"at,omitzero"`
	// Who saved it last, empty until somebody has.
	By string `json:"by"`
	// Fields fixed from outside, by path. They cannot be changed here.
	Fixed []string `json:"fixed"`
	tag   string
}

// Tag changes with the content.
func (n Now[T]) Tag() string { return n.tag }

// Section is one section's own calls.
type Section struct {
	about settings.SettingsSection
	codes []api.Code
	calls func(c *Config, tell func(ids ...string)) []api.Call
}

type (
	saving[T any] struct {
		Read api.IfMatch
		Body T
	}
	trying[T any] struct{ Body T }
	copied        struct {
		Name string `path:"name" max:"40"`
		Dry  bool   `query:"dry,optional"` // Only say what it would change.
	}
	importing struct {
		Dry  bool `query:"dry,optional"` // Only say what it would change.
		Body settings.SettingsFile
	}
	// SettingsSections are the sections the caller may read.
	SettingsSections struct { //nolint:revive // the name goes over the wire, where it stands alone
		Items []settings.SettingsSection `json:"items"`
	}
	// SettingsHistory is the last 200 saves of what the caller may read, the
	// newest first.
	SettingsHistory struct { //nolint:revive // the name goes over the wire, where it stands alone
		Items []settings.SettingsEntry `json:"items"`
	}
)

// Of gives the calls of sec. Whoever holds secrets, a permission, may send a
// stored secret to a changed address; everybody else types it in again. "" is
// nobody. codes are the refusals of the section's own Within and Check.
func Of[T any](sec *settings.Section[T], secrets string, codes ...api.Code) Section {
	about := sec.About()
	path := "/api/settings/" + about.Name
	var more []string
	if secrets != "" {
		more = []string{secrets}
	}
	keeps := func(ctx context.Context) bool { return secrets != "" && api.May(ctx, secrets) == nil }
	return Section{about: about, codes: codes, calls: func(c *Config, tell func(ids ...string)) []api.Call {
		var shows []string
		if c.Changes != nil {
			shows = []string{Kind}
		}
		return []api.Call{
			{
				Name: "settings.get_" + about.Name, Method: http.MethodGet, Path: path, Needs: about.Read, Shows: shows,
				About: "Reads settings. " + about.About,
				Handle: api.Do(func(ctx context.Context, _ struct{}) (Now[T], error) {
					cur, err := sec.Read(ctx, c.DB)
					return now(cur), err
				}),
			},
			{
				Name: "settings.save_" + about.Name, Method: http.MethodPut, Path: path, Needs: about.Edit, MayNeed: more, Codes: codes,
				About: "Saves these settings whole. A secret sent back as it was read stays as it is.",
				Handle: api.Do(func(ctx context.Context, in saving[T]) (Now[T], error) {
					cur, err := sec.Save(ctx, c.DB, settings.Save{By: c.by(ctx), Tag: string(in.Read), KeepSecrets: keeps(ctx)}, in.Body)
					if err != nil {
						return Now[T]{}, refusal(err)
					}
					tell(about.Name)
					return now(cur), nil
				}),
			},
			{
				Name: "settings.try_" + about.Name, Method: http.MethodPost, Path: path + "/try", Needs: about.Edit, MayNeed: more, Codes: codes,
				About: "Checks these settings as a save does, connections too, and writes nothing.",
				Handle: api.Do(func(ctx context.Context, in trying[T]) (api.None, error) {
					_, err := sec.Try(ctx, c.DB, settings.Save{By: c.by(ctx), KeepSecrets: keeps(ctx)}, in.Body)
					return api.None{}, refusal(err) // nil stays nil
				}),
			},
		}
	}}
}

func now[T any](c settings.Current[T]) Now[T] {
	return Now[T]{Value: c.Shown(), At: c.At, By: c.By, Fixed: c.Fixed, tag: c.Tag}
}

func (c *Config) by(ctx context.Context) string {
	if c.By != nil {
		return c.By(ctx)
	}
	if who := api.Caller(ctx); who != nil {
		return who.Name
	}
	return ""
}

// Calls gives the calls of all sections.
func Calls(c Config, sections ...Section) []api.Call {
	tell := func(...string) {}
	if c.Changes != nil {
		tell = c.Changes.Kind(Kind, api.SignedIn).Changed
	}
	a := all{c: &c, tell: tell, needs: map[string]settings.SettingsSection{}}
	var calls []api.Call
	var codes []api.Code // of the sections, each once
	for _, s := range sections {
		for _, k := range s.codes {
			if !slices.ContainsFunc(codes, func(was api.Code) bool { return was.Name == k.Name }) {
				codes = append(codes, k)
			}
		}
		calls = append(calls, s.calls(&c, tell)...)
		a.read, a.edit = append(a.read, s.about.Read), append(a.edit, s.about.Edit)
		a.needs[s.about.Name] = s.about
	}
	a.read, a.edit = unique(a.read), unique(a.edit)
	if c.Copies != nil {
		calls = append(calls, api.Call{
			Name: "settings.from_copy", Method: http.MethodPost, Path: "/api/settings/from-copy/{name}", Needs: copies.Restore.Name, MayNeed: a.edit,
			Hold: 15 * time.Minute, Codes: slices.Concat(copies.Refusals, codes),
			About:  "Brings back all settings from a copy of the data, their secrets too, as one save and without a restart. Everything else stays. You must be allowed to change every section.",
			Handle: api.Do(a.fromCopy),
		})
	}
	return append(calls,
		api.Call{
			Name: "settings.sections", Method: http.MethodGet, Path: "/api/settings", Needs: api.SignedIn, MayNeed: a.read,
			About:  "Lists the sections you may read, with every field, its limits and its default.",
			Handle: api.Do(a.sections),
		},
		api.Call{
			Name: "settings.history", Method: http.MethodGet, Path: "/api/settings/history", Needs: api.SignedIn, MayNeed: a.read,
			About:  "Lists who changed which setting when, of the sections you may read. Of a secret it says only that it changed.",
			Handle: api.Do(a.history),
		},
		api.Call{
			Name: "settings.export", Method: http.MethodGet, Path: "/api/settings/export", Needs: api.SignedIn, MayNeed: a.read,
			About:  "Gives all settings in one file, without the secrets. You must be allowed to read every section.",
			Handle: api.Do(a.export),
		},
		api.Call{
			Name: "settings.import", Method: http.MethodPost, Path: "/api/settings/import", Needs: api.SignedIn, MayNeed: a.edit, MaxBody: 4 << 20, Codes: codes,
			About:  "Brings in such a file as one save, all or nothing. You must be allowed to change every section in it.",
			Handle: api.Do(a.bringIn),
		})
}

// all is what the calls about every section need.
type all struct {
	c          *Config
	tell       func(ids ...string)
	needs      map[string]settings.SettingsSection
	read, edit []string // the permissions of the sections, each once
}

func unique(permissions []string) []string {
	all := slices.DeleteFunc(permissions, func(p string) bool { return p == api.SignedIn }) // that everybody has here
	slices.Sort(all)
	return slices.Compact(all)
}

func (a *all) sections(ctx context.Context, _ struct{}) (out SettingsSections, err error) {
	may := readable(ctx, a.needs)
	for _, s := range a.c.All.Sections() {
		ok, err := may(s.Name)
		if err != nil {
			return out, err
		}
		if ok {
			out.Items = append(out.Items, s)
		}
	}
	return out, nil
}

func (a *all) history(ctx context.Context, _ struct{}) (out SettingsHistory, err error) {
	may := readable(ctx, a.needs)
	saves, err := a.c.All.History(ctx, a.c.DB)
	if err != nil {
		return out, err
	}
	for _, e := range saves {
		ok, err := may(e.Section)
		if err != nil {
			return out, err
		}
		if ok {
			out.Items = append(out.Items, e)
		}
	}
	return out, nil
}

func (a *all) export(ctx context.Context, _ struct{}) (settings.SettingsFile, error) {
	for _, p := range a.read {
		if err := may(ctx, p); err != nil {
			return settings.SettingsFile{}, err
		}
	}
	return a.c.All.Export(ctx, a.c.DB)
}

func (a *all) bringIn(ctx context.Context, in importing) (out settings.SettingsImport, err error) {
	for name := range in.Body.Sections {
		s, ok := a.needs[name]
		if !ok {
			return out, refusal(settings.Faults{{Path: "sections." + name, Code: "unknown"}})
		}
		err = may(ctx, s.Edit)
		if err != nil {
			return out, err
		}
	}
	out, err = a.c.All.Import(ctx, a.c.DB, a.c.by(ctx), in.Body, in.Dry)
	if err != nil {
		return out, refusal(err)
	}
	if !in.Dry && len(out.Changes) > 0 {
		a.tell()
	}
	return out, nil
}

func (a *all) fromCopy(ctx context.Context, in copied) (out settings.SettingsImport, err error) {
	for _, p := range a.edit {
		err = may(ctx, p)
		if err != nil {
			return out, err
		}
	}
	err = a.c.Copies.With(ctx, in.Name, func(file string) (err error) {
		out, err = a.c.All.FromCopy(ctx, a.c.DB, a.c.by(ctx), file, in.Dry)
		return refusal(err)
	})
	if err == nil && !in.Dry && len(out.Changes) > 0 {
		a.tell()
	}
	return out, err
}

func may(ctx context.Context, permission string) error {
	if permission == api.SignedIn {
		return nil
	}
	return api.May(ctx, permission)
}

// readable answers for each section whether the caller may read it, asking
// once for each permission.
func readable(ctx context.Context, needs map[string]settings.SettingsSection) func(section string) (bool, error) {
	known := map[string]bool{}
	return func(section string) (bool, error) {
		s, ok := needs[section]
		if !ok {
			return false, nil // the app did not bring it
		}
		if was, asked := known[s.Read]; asked {
			return was, nil
		}
		err := may(ctx, s.Read)
		var no *api.Error
		if err != nil && (!errors.As(err, &no) || no.Code.Status != 403) {
			return false, err
		}
		known[s.Read] = err == nil
		return err == nil, nil
	}
}

// refusal says what a caller hears of err. Anything else is the app's own.
func refusal(err error) error {
	var faults settings.Faults
	switch {
	case errors.Is(err, settings.ErrStale):
		return api.Refuse(api.Changed, "")
	case errors.As(err, &faults):
		e := api.Refuse(api.InvalidRequest, "")
		for _, f := range faults {
			e.Fields = append(e.Fields, api.Field{Path: strings.TrimPrefix(f.Path, "."), Code: f.Code, Min: f.Min, Max: f.Max, Allowed: f.Allowed})
		}
		return e
	}
	return err
}
