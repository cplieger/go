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
// or "retention.days". In a section that is a map they are those of each entry, and without
// any the whole map decides. A map inside a section decides as a whole.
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
	case section.Kind() == reflect.Map:
		section = section.Elem()
	case len(e.Fields) == 0:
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

// basis is what an effect rests on: its fields, and the values that the app goes by there.
type basis struct {
	Values map[string]string `json:"values"`
	Fields []string          `json:"fields"`
	saved  map[string]int64  // when somebody has saved each value, zero where nobody has
}

// bases are those of each effect, by the values of now.
func (s *Set) bases(ctx context.Context, q sqlitestore.Queryer) (map[Effect]*basis, error) {
	all := map[Effect]*basis{}
	for _, e := range Effect("").Values() {
		all[Effect(e)] = &basis{Values: map[string]string{}, Fields: []string{}, saved: map[string]int64{}}
	}
	for _, r := range s.Rows {
		if err := r.rests(ctx, q, all); err != nil {
			return nil, err
		}
	}
	return all, nil
}

func (s *Section[T, S]) rests(ctx context.Context, q sqlitestore.Queryer, all map[Effect]*basis) error {
	if len(s.Effects) == 0 {
		return nil
	}
	st, err := s.Section.Get(ctx, q)
	if err != nil {
		return err
	}
	b, err := json.Marshal(st.Value)
	entries := map[string]json.RawMessage{"": b}
	if reflect.TypeFor[T]().Kind() == reflect.Map {
		entries = nil
		err = errors.Join(err, json.Unmarshal(b, &entries))
	}
	if err != nil {
		return err
	}
	saved := int64(0)
	if !st.At.IsZero() && len(st.Invalid) == 0 { // what cannot be read is no choice of anybody's
		saved = st.At.UnixMilli()
	}
	for _, e := range s.Effects {
		of, fields := all[e.Effect], e.Fields
		if len(fields) == 0 {
			fields = []string{""} // all of it
		}
		for _, f := range fields {
			of.Fields = append(of.Fields, placeOf(s.Section.Name, f))
			for name, entry := range entries {
				at := placeOf(s.Section.Name, name, f)
				of.Values[at], of.saved[at] = string(memberAt(entry, f)), saved
			}
		}
	}
	return nil
}

func (All[A]) rests(context.Context, sqlitestore.Queryer, map[Effect]*basis) error { return nil }

// placeOf is one name for several, whatever stands in them.
func placeOf(names ...string) string {
	b, _ := json.Marshal(names) // texts alone
	return string(b)
}

// holds says that a yes to b, of the time seen, is one to now as well: no field is new, and
// each value is the same or somebody has saved it since. A version of the app that ran at
// seen sends each field it has with a save, so none of them is a start value then.
func (b *basis) holds(seen int64, now *basis) bool {
	for _, f := range now.Fields {
		if !slices.Contains(b.Fields, f) {
			return false
		}
	}
	for at, value := range now.Values {
		if was, is := b.Values[at]; (!is || was != value) && now.saved[at] <= seen {
			return false
		}
	}
	return true
}

// memberAt is the value at path in b, and all of b for no path.
func memberAt(b []byte, path string) []byte {
	if path == "" {
		return b
	}
	for name := range strings.SplitSeq(path, ".") {
		var members map[string]json.RawMessage
		if json.Unmarshal(b, &members) != nil {
			return nil
		}
		b = members[name]
	}
	return b
}

// Part is the table that says for which effects somebody has confirmed the settings, for the
// file that they are in. A restore begins without its rows, so the app asks once more: what a
// backup brings back can keep less than the settings of today, and trust more.
func Part() sqlitestore.Part {
	return sqlitestore.Part{Name: "settingsapi", NoBackup: []string{"settingsapi_confirmed"}, Steps: []sqlitestore.Step{{SQL: `
create table settingsapi_confirmed(
  effect text not null primary key,
  confirmed_at integer not null,
  confirmed_by text not null,
  seen_at integer not null,
  basis text not null
) strict, without rowid;`}}}
}

// Begin comes first at each start of the app, before any job. An app can have data that is
// older than its settings, as when these were kept elsewhere before, and then goes by start
// values that nobody has chosen: a history that was to stay for ever is gone after a week. So
// hasData says whether there is anything that the settings could delete, trust or share.
// While there is not, they count as confirmed from now on.
//
// An effect is asked about once more when a version of the app rests it on a new field, or
// goes by another value that nobody has saved, such as fewer days. So a Default gives the same
// each time. What is in no Effects is never asked about.
func (s *Set) Begin(ctx context.Context, tx *sqlitestore.Tx, hasData bool) error {
	now, err := s.bases(ctx, tx)
	if err != nil {
		return err
	}
	for effect, b := range now {
		yes := !hasData || len(b.Fields) == 0
		if !yes {
			if yes, err = confirmedFor(ctx, tx, effect, b); err != nil {
				return err
			}
		}
		if !yes {
			_, err = tx.ExecContext(ctx, "delete from settingsapi_confirmed where effect = ?", effect)
		} else {
			err = confirm(ctx, tx, effect, "", b, "update set seen_at = excluded.seen_at, basis = excluded.basis")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func confirmedFor(ctx context.Context, tx *sqlitestore.Tx, effect Effect, now *basis) (bool, error) {
	type row struct {
		basis string
		seen  int64
	}
	was, is, err := sqlitestore.One(ctx, tx, func(r *sql.Rows) (was row, err error) {
		err = r.Scan(&was.seen, &was.basis)
		return was, err
	}, "select seen_at, basis from settingsapi_confirmed where effect = ?", effect)
	if err != nil || !is {
		return false, err
	}
	var b basis
	if json.Unmarshal([]byte(was.basis), &b) != nil {
		return false, nil // it is asked about once more
	}
	return b.holds(was.seen, now), nil
}

// AskAgain takes each yes back, for an app whose data is in another file than its settings:
// when a restore has brought that one back alone, call it before [Set.Begin].
func AskAgain(ctx context.Context, tx *sqlitestore.Tx) error {
	_, err := tx.ExecContext(ctx, "delete from settingsapi_confirmed")
	return err
}

// Confirmed says whether the app may do by its settings what nobody can take back: delete by
// age or number, trust, share, or start work that changes something outside of it. Beside an
// error it is false.
func Confirmed(ctx context.Context, q sqlitestore.Queryer, effect Effect) (bool, error) {
	open, err := waiting(ctx, q)
	return err == nil && !slices.Contains(open, effect), err
}

// waiting are the effects that nobody has confirmed the settings for.
func waiting(ctx context.Context, q sqlitestore.Queryer) ([]Effect, error) {
	done, err := sqlitestore.All(ctx, q, func(r *sql.Rows) (e Effect, err error) {
		err = r.Scan(&e)
		return e, err
	}, "select effect from settingsapi_confirmed")
	open := []Effect{}
	for _, e := range Effect("").Values() {
		if !slices.Contains(done, Effect(e)) {
			open = append(open, Effect(e))
		}
	}
	return open, err
}

// confirm writes a yes down. again says what happens to one that is there.
func confirm(ctx context.Context, tx *sqlitestore.Tx, effect Effect, who string, b *basis, again string) error {
	text, err := json.Marshal(b)
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	_, err = tx.ExecContext(ctx, "insert into settingsapi_confirmed values(?, ?, ?, ?, ?) on conflict do "+again, effect, now, who, now, string(text)) //nolint:gosec // again is a text of this file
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
	err := s.write(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		now, err := s.bases(ctx, tx)
		for effect, b := range now {
			if err == nil {
				err = confirm(ctx, tx, effect, s.Who(ctx), b, "nothing")
			}
		}
		return err
	})
	if err == nil {
		err = s.land(ctx)
	}
	return none, err
}
