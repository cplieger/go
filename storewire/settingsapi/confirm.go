package settingsapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
)

// Effect is what an app does by its settings that nobody can take back.
type Effect string

// The effects.
const (
	Deletes Effect = "deletes" // by age or number
	Trusts  Effect = "trusts"  // a folder, an address, a sender
	Shares  Effect = "shares"  // with others
	Starts  Effect = "starts"  // work that changes something outside of the app
)

// Values are the effects.
func (Effect) Values() []string {
	return []string{string(Deletes), string(Trusts), string(Shares), string(Starts)}
}

// Bytes bounds an effect.
func (Effect) Bytes() (lo, hi int) { return 1, 16 }

// SectionEffect is an effect of a section and the fields that decide about it, such as "days"
// or "retention.days". A map decides as a whole: a path ends at it, and a section that is one
// has no Fields here.
type SectionEffect struct {
	Effect Effect   `json:"effect"`
	Fields []string `json:"fields"`
}

// effects are those of the section as the list of the sections has them. blind says that the
// set cannot tell whether somebody who may save it may read it.
func (s *Section[T, S]) effects(blind bool) ([]SectionEffect, error) {
	if blind && len(s.Effects) > 0 {
		return nil, errors.New("its Effects need the May of the set: only whoever may read the section confirms it, and hears from a check what a save deletes")
	}
	all := make([]SectionEffect, len(s.Effects))
	for i, e := range s.Effects {
		if err := e.fits(reflect.TypeFor[T]()); err != nil {
			return nil, err
		}
		all[i] = SectionEffect{Effect: e.Effect, Fields: append([]string{}, e.Fields...)}
	}
	if s.Removes != nil && !slices.ContainsFunc(all, func(e SectionEffect) bool { return e.Effect == Deletes }) {
		return nil, errors.New("its Removes needs the effect deletes in Effects, with the fields")
	}
	return all, nil
}

// fits refuses what a page could not show to whoever confirms the settings.
func (e *SectionEffect) fits(section reflect.Type) error {
	switch {
	case !slices.Contains(e.Effect.Values(), string(e.Effect)):
		return fmt.Errorf("there is no effect %q", e.Effect)
	case section.Kind() != reflect.Struct && len(e.Fields) > 0:
		return fmt.Errorf("its effect %q names a field, and the section is a map", e.Effect)
	case section.Kind() == reflect.Struct && len(e.Fields) == 0:
		return fmt.Errorf("its effect %q names no field", e.Effect)
	}
	for _, f := range e.Fields {
		if !hasField(section, strings.Split(f, ".")) {
			return fmt.Errorf("its effect %q names %q, which is no field of the section", e.Effect, f)
		}
	}
	return nil
}

// hasField follows a path such as retention.days.
func hasField(t reflect.Type, path []string) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if len(path) == 0 {
		return true
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	for f := range t.Fields() {
		switch {
		case f.Anonymous && f.Tag.Get("json") == "": // its members are those of t
			if hasField(f.Type, path) {
				return true
			}
		case f.IsExported() && memberName(f) == path[0]:
			return hasField(f.Type, path[1:])
		}
	}
	return false
}

// basis is what the app does by its start values, a line for each field of an effect with what
// it begins with. A version that begins with fewer days, or deletes by a new field, has a line
// that nobody has said yes to.
func (s *Set) basis() (string, error) {
	all := []string{}
	for _, r := range s.Rows {
		of, err := r.basis()
		if err != nil {
			return "", err
		}
		all = append(all, of...)
	}
	slices.Sort(all)
	return strings.Join(all, "\n"), nil
}

func (s *Section[T, S]) basis() (all []string, _ error) {
	var start T
	if s.Section.Default != nil {
		start = s.Section.Default()
	}
	b, err := json.Marshal(start)
	if err != nil {
		return nil, err
	}
	for _, e := range s.Effects {
		of := s.Section.Name + " " + string(e.Effect) + " "
		if len(e.Fields) == 0 {
			all = append(all, of+string(b))
		}
		for _, f := range e.Fields {
			all = append(all, of+f+" "+string(memberAt(b, strings.Split(f, "."))))
		}
	}
	return all, nil
}

func (All[A]) basis() ([]string, error) { return nil, nil }

// memberAt is the value at path in b, and nothing where a start value does not have it.
func memberAt(b []byte, path []string) []byte {
	for _, name := range path {
		var members map[string]json.RawMessage
		if json.Unmarshal(b, &members) != nil {
			return nil
		}
		b = members[name]
	}
	return b
}

// Part is the table that says whether somebody has confirmed the settings, for the file that
// they are in. A restore begins without its row, so the app asks once more: what a backup
// brings back can keep less than the settings of today, and trust more.
func Part() sqlitestore.Part {
	return sqlitestore.Part{Name: "settingsapi", NoBackup: []string{"settingsapi_confirmed"}, Steps: []sqlitestore.Step{{SQL: `
create table settingsapi_confirmed(
  one integer not null primary key check(one = 1),
  confirmed_at integer not null,
  confirmed_by text not null,
  basis text not null
) strict;`}}}
}

// Begin comes first at each start of the app, before any job. An app can have data that is
// older than its settings, as when these were kept elsewhere before, and then goes by start
// values that nobody has chosen: a history that was to stay for ever is gone after a week. So
// hasData says whether there is anything that the settings could delete, trust or share.
// While there is not, they count as confirmed from now on, and so do settings without Effects.
// A version of the app that begins with other values in what an effect rests on is asked about
// once more, so a Default gives the same each time.
func (s *Set) Begin(ctx context.Context, tx *sqlitestore.Tx, hasData bool) error {
	basis, err := s.basis()
	if err != nil {
		return err
	}
	was, is, err := sqlitestore.One(ctx, tx, func(r *sql.Rows) (was string, err error) {
		err = r.Scan(&was)
		return was, err
	}, "select basis from settingsapi_confirmed")
	if err != nil || is && covers(was, basis) {
		return err
	}
	if err = AskAgain(ctx, tx); err != nil || hasData && basis != "" {
		return err
	}
	return confirm(ctx, tx, "", basis)
}

// covers says that each line of now is in was. An app that no longer deletes by a field has
// nothing new to ask.
func covers(was, now string) bool {
	before := strings.Split(was, "\n")
	for line := range strings.SplitSeq(now, "\n") {
		if line != "" && !slices.Contains(before, line) {
			return false
		}
	}
	return true
}

// AskAgain takes the yes back, for an app whose data is in another file than its settings: when
// a restore has brought that one back alone, call it before [Set.Begin].
func AskAgain(ctx context.Context, tx *sqlitestore.Tx) error {
	_, err := tx.ExecContext(ctx, "delete from settingsapi_confirmed")
	return err
}

// Confirmed says whether the app may go by its settings in what nobody can take back. Before,
// it deletes nothing by age or number, trusts nothing, shares nothing and changes nothing
// outside of itself. Beside an error it is false.
func Confirmed(ctx context.Context, q sqlitestore.Queryer) (bool, error) {
	_, is, err := sqlitestore.One(ctx, q, func(r *sql.Rows) (one int, err error) {
		err = r.Scan(&one)
		return one, err
	}, "select one from settingsapi_confirmed")
	return is && err == nil, err
}

// confirm keeps the first one who has confirmed them.
func confirm(ctx context.Context, tx *sqlitestore.Tx, who, basis string) error {
	_, err := tx.ExecContext(ctx, "insert into settingsapi_confirmed values(1, ?, ?, ?) on conflict do nothing", time.Now().UnixMilli(), who, basis)
	return err
}

// confirmer is who may confirm the settings, since to confirm a start value that deletes is to
// save it: whoever could read and save every section by hand. The rights beside that of access
// are for May.
func (s *Set) confirmer() (access httpwire.Access, rights, actions []string) {
	access, rights = s.Save, []string{s.Save.Scope}
	recent := access.RecentAuth
	for _, p := range s.sections {
		if strictness(p.save) > strictness(access) {
			access = p.save
		}
		recent, rights = max(recent, p.save.RecentAuth), both(rights, []string{p.save.Scope})
		if s.May != nil { // without it, reading and saving take the same right
			rights = both(rights, []string{p.readRight})
		}
		if p.action != "" {
			actions = both(actions, []string{p.action})
		}
	}
	access.RecentAuth = recent
	return access, slices.DeleteFunc(rights, func(r string) bool { return r == "" || r == access.Scope }), actions
}

func strictness(a httpwire.Access) int {
	switch {
	case a.PersonOnly:
		return 2
	case a.Class == httpwire.Session:
		return 1
	}
	return 0
}

func (s *Set) confirm(ctx context.Context, _ httpwire.NoParts) (none httpwire.None, _ error) {
	if err := s.hasAll(ctx, s.confirms); err != nil {
		return none, err
	}
	for _, p := range s.sections {
		if err := p.lacks(ctx, httpwire.RequirePerson); err != nil {
			return none, err
		}
	}
	basis, err := s.basis()
	if err != nil {
		return none, err
	}
	err = s.write(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error { return confirm(ctx, tx, s.Who(ctx), basis) })
	if err == nil {
		err = s.land(ctx)
	}
	return none, err
}
