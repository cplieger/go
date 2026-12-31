package settingsapi

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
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
	case section.Kind() == reflect.Struct && len(e.Fields) == 0:
		return fmt.Errorf("its effect %q names no field", e.Effect)
	}
	for _, f := range e.Fields {
		if typeAt(section, f) == nil {
			return fmt.Errorf("its effect %q names %q, which is no field of the section", e.Effect, f)
		}
	}
	return nil
}

// typeAt is the type of the field at a path such as retention.days, and nil where t has none.
func typeAt(t reflect.Type, path string) reflect.Type {
	if t.Kind() == reflect.Map { // each entry has the fields
		t = t.Elem()
	}
	if path == "" {
		return t
	}
	for name := range strings.SplitSeq(path, ".") {
		if t = memberType(t, name); t == nil {
			return nil
		}
	}
	return t
}

func memberType(t reflect.Type, name string) reflect.Type {
	if t = opened(t); t.Kind() != reflect.Struct {
		return nil
	}
	for f := range t.Fields() {
		if isPart(f) { // its members are those of t
			if in := memberType(f.Type, name); in != nil {
				return in
			}
		} else if f.IsExported() && memberName(f) == name {
			return f.Type
		}
	}
	return nil
}

// opened is t, and what a pointer or a [httpwire.Null] is of.
func opened(t reflect.Type) reflect.Type {
	for {
		v, is := nullOf(t)
		switch {
		case is:
			t = v
		case t.Kind() == reflect.Pointer:
			t = t.Elem()
		default:
			return t
		}
	}
}

// nullOf is the T of a [httpwire.Null].
func nullOf(t reflect.Type) (reflect.Type, bool) {
	if t.Kind() != reflect.Struct || t.PkgPath() != nullPkg || !strings.HasPrefix(t.Name(), "Null[") {
		return nil, false
	}
	v, _ := t.FieldByName("V")
	return v.Type, true
}

var nullPkg = reflect.TypeFor[httpwire.Null[int]]().PkgPath()

func isPart(f reflect.StructField) bool { return f.Anonymous && f.Tag.Get("json") == "" }

// leaves are the names of all that decides at and below a field of type t. A version that adds
// a member to it has another one, also where nobody has named that.
func leaves(t reflect.Type, at string, within ...reflect.Type) (all []string) {
	switch t = opened(t); t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return leaves(t.Elem(), at, within...)
	case reflect.Struct:
		if slices.Contains(within, t) {
			break
		}
		for f := range t.Fields() {
			switch {
			case isPart(f):
				all = append(all, leaves(f.Type, at, append(within, t)...)...)
			case f.IsExported():
				all = append(all, leaves(f.Type, at+"."+memberName(f), append(within, t)...)...)
			}
		}
	}
	if len(all) == 0 {
		all = []string{at}
	}
	return all
}

// basis is what an effect rests on: its fields with all below them, and the values that the app
// goes by there.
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
	st, err := s.Section.Stored(ctx, q)
	if err != nil {
		return err
	}
	entries, err := entriesOf(st.Value)
	if err != nil {
		return err
	}
	for _, e := range s.Effects {
		fields := e.Fields
		if len(fields) == 0 {
			fields = []string{""} // all of it
		}
		for _, f := range fields {
			for _, leaf := range leaves(typeAt(reflect.TypeFor[T](), f), f) {
				all[e.Effect].Fields = append(all[e.Effect].Fields, placeOf(s.Section.Name, leaf))
			}
			for name, entry := range entries {
				all[e.Effect].add(placeOf(s.Section.Name, name, f), string(memberAt(entry, f)), st.At, unread(&st, name, f))
			}
		}
	}
	return nil
}

// entriesOf are the entries of a section that is a map, and else the section under no name.
func entriesOf[T any](value T) (map[string]json.RawMessage, error) {
	b, err := json.Marshal(value)
	if reflect.TypeFor[T]().Kind() != reflect.Map || err != nil {
		return map[string]json.RawMessage{"": b}, err
	}
	var entries map[string]json.RawMessage
	err = json.Unmarshal(b, &entries)
	return entries, err
}

// inEntry is a field as Removes names it, "" for all of the entry.
func inEntry(entry, field string) string {
	if entry == "" {
		return field
	}
	return strings.TrimSuffix("["+entry+"]."+field, ".")
}

func (b *basis) add(at, value string, saved time.Time, unread bool) {
	switch {
	case unread: // it is nobody's choice, and asked about even where it is the same
		value = "unread " + value
	case !saved.IsZero():
		b.saved[at] = saved.UnixMilli()
	}
	b.Values[at] = value
}

// unread says that this version cannot read what is stored at field, or in the entry of a map.
func unread[T any](st *settings.Stored[T], entry, field string) bool {
	path := inEntry(entry, field)
	return slices.ContainsFunc(st.Invalid, func(f errcode.Field) bool {
		return path == "" || f.Path == "body" || touched(f.Path, []string{path})
	})
}

func (All[A]) rests(context.Context, sqlitestore.Queryer, map[Effect]*basis) error { return nil }

// placeOf is one name for several, whatever stands in them.
func placeOf(names ...string) string {
	b, _ := json.Marshal(names) // texts alone
	return string(b)
}

// holds says that a yes to b, of the time seen, is one to now as well: no field is new, and
// each value is the same or somebody has saved it since. The version of the app that ran at
// seen had all fields, and a save has each of them, so none of them is a start value then. What
// a file of settings changes is no save of this kind: see changedBy.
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
	return sqlitestore.Part{Name: "settingsapi", NoBackup: []string{"settingsapi_confirmed", "settingsapi_waits", "settingsapi_shorter"}, Steps: []sqlitestore.Step{{SQL: `
create table settingsapi_confirmed(
  effect text not null primary key,
  confirmed_at integer not null,
  confirmed_by text not null,
  seen_at integer not null,
  basis text not null
) strict, without rowid;
create table settingsapi_waits(
  effect text not null primary key,
  since integer not null
) strict, without rowid;`}, {SQL: `
create table settingsapi_shorter(
  section text not null primary key,
  saved_at integer not null
) strict, without rowid;`}, {SQL: `
alter table settingsapi_shorter add column again_at integer not null default 0;`}}}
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
//
// It also gives the day of [SparedBefore] once more, at the first start after it.
func (s *Set) Begin(ctx context.Context, tx *sqlitestore.Tx, hasData bool) error {
	if err := spareAgain(ctx, tx); err != nil {
		return err
	}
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
			err = wait(ctx, tx, effect)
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

// changedBy takes the yes back for each effect that a file of settings has changed, was being
// what it rested on before. The file can come from an older version or an old backup, and
// nobody has seen what it does to the data of today.
func (s *Set) changedBy(ctx context.Context, tx *sqlitestore.Tx, was map[Effect]*basis) error {
	if !s.confirmable() {
		return nil
	}
	now, err := s.bases(ctx, tx)
	for effect, b := range now {
		if err == nil && !maps.Equal(b.Values, was[effect].Values) {
			err = wait(ctx, tx, effect)
		}
	}
	return err
}

// tag is what a yes is about: all values that an effect rests on, and since when each effect
// waits. So one from before a restore is no yes after it, also where the values are the same.
func (*Set) tag(ctx context.Context, q sqlitestore.Queryer, now map[Effect]*basis) (string, error) {
	waits, err := sqlitestore.All(ctx, q, func(r *sql.Rows) (w string, err error) {
		err = r.Scan(&w)
		return w, err
	}, "select effect || ' ' || since from settingsapi_waits order by effect")
	b, e := json.Marshal([]any{now, waits})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16]), errors.Join(err, e)
}

// wait takes the yes to an effect back. One that waits already waits since then.
func wait(ctx context.Context, tx *sqlitestore.Tx, effect Effect) error {
	_, e1 := tx.ExecContext(ctx, "delete from settingsapi_confirmed where effect = ?", effect)
	_, e2 := tx.ExecContext(ctx, "insert into settingsapi_waits values(?, ?) on conflict do nothing", effect, time.Now().UnixMilli())
	return errors.Join(e1, e2)
}

// AskAgain takes each yes back, for an app that has other data under its settings than somebody
// has said yes to: a restore has brought back a file with data alone, or its WentBack carries
// the data of today into the state of before. Call it before [Set.Begin].
func AskAgain(ctx context.Context, tx *sqlitestore.Tx) error {
	_, e1 := tx.ExecContext(ctx, "delete from settingsapi_confirmed")
	// What waits already waits anew, or a page from before could still say yes to other data.
	_, e2 := tx.ExecContext(ctx, "delete from settingsapi_waits")
	return errors.Join(e1, e2)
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

// CondUnconfirmed is the code of [Conditions].
const CondUnconfirmed = "settings_unconfirmed"

// ConditionCodes is the code of [Conditions], for the list of the app.
func ConditionCodes() health.Codes {
	return health.Codes{{
		Name: CondUnconfirmed, Level: health.LevelWarning, Urgent: true,
		Meaning: "Somebody has to say that the settings are right: the app has data from before them, or a restore, a file or a new version has changed what it goes by. Until then it leaves alone what it would do by them that nobody can take back.",
		Facts:   []health.FactSpec{{Name: "effects", Kind: health.FactText, Meaning: "What waits, of deletes, trusts, shares and starts, with a comma and a blank between two."}},
	}}
}

// Conditions says for the status of the app that somebody has to confirm the settings, since
// when, and what waits for it. It has one condition or none.
func Conditions(ctx context.Context, q sqlitestore.Queryer) ([]health.Condition, error) {
	first := time.Time{}
	waits, err := sqlitestore.All(ctx, q, func(r *sql.Rows) (e string, err error) {
		var since int64
		err = r.Scan(&e, &since)
		if at := time.UnixMilli(since); first.IsZero() || at.Before(first) {
			first = at
		}
		return e, err
	}, "select effect, since from settingsapi_waits")
	if err != nil || len(waits) == 0 {
		return nil, err
	}
	slices.SortFunc(waits, func(a, b string) int {
		order := Effect("").Values()
		return slices.Index(order, a) - slices.Index(order, b)
	})
	c := health.Condition{Code: CondUnconfirmed, Level: health.LevelWarning, Since: first.UTC().Truncate(time.Second)}
	c.Facts.SetText("effects", health.Text(strings.Join(waits, ", ")))
	return []health.Condition{c}, nil
}

// confirm writes a yes down. again says what happens to one that is there.
func confirm(ctx context.Context, tx *sqlitestore.Tx, effect Effect, who string, b *basis, again string) error {
	text, err := json.Marshal(b)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "delete from settingsapi_waits where effect = ?", effect); err != nil {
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

func (s *Set) confirm(ctx context.Context, c httpwire.NoParts) (none httpwire.None, _ error) {
	if err := s.hasAll(ctx, s.confirms); err != nil {
		return none, err
	}
	for _, p := range s.sections {
		if err := p.lacks(ctx, httpwire.RequirePerson); err != nil {
			return none, err
		}
	}
	err := s.write(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error { return s.yes(ctx, tx, c.IfMatch) })
	if err == nil {
		err = s.land(ctx)
	}
	return none, err
}

// yes confirms all that waits, for somebody who has seen what tag is of.
func (s *Set) yes(ctx context.Context, tx *sqlitestore.Tx, tag string) error {
	open, err := waiting(ctx, tx)
	if err != nil || len(open) == 0 { // it is sent again, or somebody else was faster
		return err
	}
	now, err := s.bases(ctx, tx)
	if err != nil {
		return err
	}
	if today, err := s.tag(ctx, tx, now); err != nil || today != tag {
		return cmp.Or(err, settings.ErrStale)
	}
	for _, effect := range open {
		if err := confirm(ctx, tx, effect, s.Who(ctx), now[effect], "nothing"); err != nil {
			return err
		}
	}
	return s.spareAll(ctx, tx, open)
}

// spareAll gives the day of [SparedBefore] after a yes to what deletes: nobody has chosen these
// values, and the version before can have kept everything for ever.
func (s *Set) spareAll(ctx context.Context, tx *sqlitestore.Tx, confirmed []Effect) error {
	if !slices.Contains(confirmed, Deletes) {
		return nil
	}
	for _, p := range s.sections {
		if !p.deletes {
			continue
		}
		if err := spare(ctx, tx, p.name); err != nil {
			return err
		}
	}
	return nil
}
