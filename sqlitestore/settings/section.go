package settings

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

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
)

// Section is a group of settings that is saved as a whole. T is a struct, or a
// map[string]any for a form that is only known while the app runs.
type Section[T any] struct {
	// Name is the section's for good, "mail": lower case letters, digits and _.
	Name string
	// Default returns the values before anybody has saved, a new one each time.
	// Nil is the zero value of T. A field added later has its default too. A
	// pointer that stays nil tells "never chosen" from "chosen".
	Default func() T
	// Check says what is wrong with a value, with paths inside the section, in the
	// form of [Stored.Changed]: a field of a struct after a dot, the key of a map in
	// brackets, "retry.times" or "[medium].memory" or "headers[X-App]". It looks at
	// nothing else: a check of two sections, or of the app's own rows, runs after Set
	// in the same save.
	Check func(f Findings, v T)
	// Secrets are kept apart from T, which never holds one.
	Secrets []Secret
	// Local says that the values belong to this installation: its address, the mail
	// server, the sign-in service, the trusted proxies.
	// After a restore or an import they are as they were, and those of the file
	// stand in [Stored.Offered] until a person has decided.
	Local bool

	seal   *sealed.Sealer
	bounds Bounds
}

// Findings takes what a [Section.Check] has against a value.
type Findings interface {
	// Refuse refuses what stands at path. restsOn names all fields the finding rests
	// on, that of path too. When none of them has changed, it was there before, as
	// after an update with a stricter rule, and keeps nobody from saving something
	// else. A finding that names none, or a field there is not, always stands.
	Refuse(path string, code errcode.Code, restsOn ...string)
	// RefuseRange is Refuse with [errcode.FieldRange] and the limits, for the page.
	RefuseRange(path string, limits errcode.Range, restsOn ...string)
}

type finding struct {
	errcode.Field
	restsOn []string
}

type findings []finding

func (f *findings) Refuse(path string, code errcode.Code, restsOn ...string) {
	*f = append(*f, finding{errcode.Field{Path: path, Code: code}, restsOn})
}

func (f *findings) RefuseRange(path string, limits errcode.Range, restsOn ...string) {
	*f = append(*f, finding{errcode.Field{Path: path, Code: errcode.FieldRange, Range: &limits}, restsOn})
}

func (f findings) fields() (all errcode.FieldErrors) {
	for _, x := range f {
		all = append(all, x.Field)
	}
	return all
}

// Stored is a section as it is in the file.
type Stored[T any] struct {
	Value T
	// Tag goes to the page and comes back with its save. It is 26 letters and
	// digits, also before the first save.
	Tag string
	At  time.Time // zero before the first save
	Who string
	// Secrets says how each one is, never what it is.
	Secrets map[string]SecretState
	// Offered are the values of a backup or an imported file for a section that is
	// Local, when they differ. They have no effect. The next Set ends the offer,
	// whether it takes them or not. Who may take them is for the app to say.
	Offered *T
	// Changed are the paths of the fields a Set or Change has changed. Work that
	// follows from the section hangs on it. What else the same button saves does not.
	Changed []string
	// Repeated says that a page has sent this save once more after a broken
	// connection. It was saved then with all that the app has saved beside it, and
	// somebody can have changed that since: the app saves nothing now.
	Repeated bool
	// Invalid is what this version no longer takes of the stored value. Value has
	// it all the same, but for what is in Unread.
	Invalid errcode.FieldErrors
	// Unread are the paths of what nobody can read any more, such as a field that has
	// another type now: Value has its default there. "body" is all of the section.
	Unread []string

	isNew bool
	whole bool // nobody can read any of it
}

// FieldOpenSecret says that a key of a map is named like a secret, "Authorization" among
// headers, and has a text. It would stand in every backup.
const FieldOpenSecret errcode.Code = "secret_in_the_open"

// Input is a section as a page sends it.
type Input[T any] struct {
	Tag string
	// Mark is equal for two sendings of one save and for nothing else: a digest of who
	// sends it and of all they send. It is stored, and a save can hold a password, so
	// it is made with a key. Without one no save is known again.
	Mark  string
	Value T
	// Secrets are the ones to change. One that is not named stays.
	Secrets map[string]SecretChange
}

// row is a section as a row.
type row struct {
	body, tag, was, mark, who string
	at                        int64
	offered                   sql.NullString
	isNew                     bool // nobody has saved the section, and the tag is that of all such
}

// anew gives a row a new tag that no save has led to: what a page has sent before may
// not have landed in this file.
func (r *row) anew() { r.tag, r.was, r.mark = newTag(), "", "" }

func (r row) put(ctx context.Context, tx *sqlitestore.Tx, name string) error {
	_, err := tx.ExecContext(ctx, "insert into settings_sections values(?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8) on conflict do update set body=?2, tag=?3, was=?4, mark=?5, who=?6, at=?7, offered=?8", name, r.body, r.tag, r.was, r.mark, r.who, r.at, r.offered)
	return err
}

func (s *Section[T]) about() about { return about{name: s.Name, local: s.Local, secrets: s.Secrets} }

func (s *Section[T]) stored(ctx context.Context, q sqlitestore.Queryer) (row, error) {
	r, there, err := sqlitestore.One(ctx, q, func(rows *sql.Rows) (r row, err error) {
		err = rows.Scan(&r.body, &r.tag, &r.was, &r.mark, &r.who, &r.at, &r.offered)
		return r, err
	}, "select body, tag, was, mark, who, at, offered from settings_sections where name = ?", s.Name)
	r.isNew = r.body == "" // there can be an offer for a section that nobody has saved
	if err == nil && !there {
		r.tag, _, err = sqlitestore.One(ctx, q, text1, "select tag from settings_unsaved")
	}
	return r, err
}

// ErrInvalid says that this version does not take what is stored, as [Section.Get] has it.
var ErrInvalid = errors.New("settings: a stored value is not valid")

// InvalidError is [ErrInvalid] with the fields.
type InvalidError struct {
	Section string
	Fields  errcode.FieldErrors
}

func (e *InvalidError) Error() string {
	return fmt.Sprintf("%v: section %q: %s", ErrInvalid, e.Section, paths(e.Fields))
}

// Is reports [ErrInvalid].
func (*InvalidError) Is(target error) bool { return target == ErrInvalid }

// Get returns the values for whoever acts by them, and [ErrInvalid] in place of a value that
// nobody has chosen: one that this version does not take, or the default of one that it
// cannot read. restsOn are the fields that the caller acts by, in the form of
// [Section.Check]. Without one, all have to be valid. A page takes [Section.Stored].
func (s *Section[T]) Get(ctx context.Context, q sqlitestore.Queryer, restsOn ...string) (T, error) {
	for _, on := range restsOn {
		if !has(reflect.TypeFor[T](), on) {
			return *new(T), fmt.Errorf("%w: section %q has nothing at %q", ErrConfig, s.Name, on)
		}
	}
	st, err := s.Stored(ctx, q)
	if err != nil {
		return *new(T), err
	}
	bad := slices.DeleteFunc(st.Invalid, func(f errcode.Field) bool {
		return len(restsOn) > 0 && !st.whole && !slices.ContainsFunc(restsOn, func(on string) bool { return touches(f.Path, on) })
	})
	if len(bad) > 0 {
		return *new(T), &InvalidError{Section: s.Name, Fields: bad}
	}
	return st.Value, nil
}

// Stored reads the section as it is stored, for a page: also what is not valid, so that a
// person can repair it.
func (s *Section[T]) Stored(ctx context.Context, q sqlitestore.Queryer) (Stored[T], error) {
	r, err := s.stored(ctx, q)
	if err != nil {
		return Stored[T]{}, err
	}
	return s.read(ctx, q, r)
}

func (s *Section[T]) read(ctx context.Context, q sqlitestore.Queryer, r row) (st Stored[T], err error) {
	if st.Value, st.Invalid, err = s.decode(r.body); err != nil {
		return st, err
	}
	if st.whole = s.broken(r.body, st.Invalid); st.whole && len(st.Invalid) == 0 { // null in the place of all of it
		st.Invalid = errcode.FieldErrors{{Path: wholeBody, Code: errcode.FieldMalformed}}
	}
	for _, f := range st.Invalid {
		st.Unread = append(st.Unread, f.Path)
	}
	if st.Secrets, err = s.states(ctx, q); err != nil {
		return st, err
	}
	st.Tag, st.Who, st.isNew = r.tag, r.who, r.isNew
	if r.at != 0 {
		st.At = time.UnixMilli(r.at)
	}
	st.Invalid = append(st.Invalid, s.check(st.Value).fields()...)
	if r.offered.Valid {
		v, _, err := s.decode(r.offered.String)
		if err != nil {
			return st, err
		}
		st.Offered = &v
	}
	return st, nil
}

// offer lays the values of a file beside those of today, which stay. Of the secrets that
// the other side had it says which ones a person has to give.
func (s *Section[T]) offer(ctx context.Context, tx *sqlitestore.Tx, today row, body string, had []string) (again []string, err error) {
	a, _, e1 := s.decode(today.body)
	b, _, e2 := s.decode(body)
	if e := errors.Join(e1, e2); e != nil {
		return nil, e
	}
	if at := s.openText(b); len(at) > 0 {
		return nil, errcode.FieldErrors{{Path: Join(s.Name, sayable(reflect.TypeFor[T](), at[0])), Code: FieldOpenSecret}}
	}
	diff, err := s.differences(a, b)
	if err != nil {
		return nil, err
	}
	// Only the fields there are: one that nobody knows can hold a secret.
	known, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	today.anew()
	today.offered = sql.NullString{String: string(known), Valid: len(diff) > 0}
	have, err := s.states(ctx, tx)
	if err == nil {
		err = today.put(ctx, tx, s.Name)
	}
	for _, x := range s.Secrets {
		if err != nil || have[x.Name] == Usable || have[x.Name] == NotSet && !slices.Contains(had, x.Name) {
			continue
		}
		again = append(again, s.Name+"."+x.Name)
		if have[x.Name] == NotSet {
			err = secretRow{name: x.Name, binding: newBinding(), at: now()}.put(ctx, tx, s.Name)
		}
	}
	if err == nil {
		_, err = tx.Changed(ctx, partName+"."+s.Name)
	}
	return again, err
}

func (s *Section[T]) invalid(ctx context.Context, q sqlitestore.Queryer) (errcode.FieldErrors, error) {
	st, err := s.Stored(ctx, q)
	return st.Invalid, err
}

func (s *Section[T]) check(v T) (all findings) {
	if s.bounds != nil {
		bad, err := s.bounds(v)
		if err != nil {
			all.Refuse(wholeBody, errcode.FieldMalformed)
		}
		for _, f := range bad {
			all = append(all, finding{f, []string{f.Path}}) // an update can have moved the limit
		}
	}
	if s.Check != nil {
		s.Check(&all, v)
	}
	for _, at := range s.openText(v) {
		all.Refuse(at, FieldOpenSecret, at)
	}
	for i := range all {
		all[i].Path = sayable(reflect.TypeFor[T](), all[i].Path)
	}
	return all
}

// Set puts the section into the app's save, which has to end well for it to be
// saved. who stands in the history, such as a person's name. The error is [ErrStale],
// with the stored section, when the tag is an old one, or an [errcode.FieldErrors].
// Whoever goes on after an error saves nothing of the section.
//
// Every Set gives a new tag, also when nothing of the section is new: the app can save
// rows of its own beside it, and the next page must not write over them unseen.
func (s *Section[T]) Set(ctx context.Context, tx *sqlitestore.Tx, who string, in Input[T]) (Stored[T], error) {
	r, err := s.stored(ctx, tx)
	if err != nil {
		return Stored[T]{}, err
	}
	old, err := s.read(ctx, tx, r)
	if err != nil {
		return old, err
	}
	if in.Tag != r.tag {
		old.Repeated = in.Mark != "" && in.Mark == r.mark && in.Tag == r.was
		if old.Repeated {
			return old, nil
		}
		return old, ErrStale
	}
	diff, err := s.differences(old.Value, in.Value)
	if err != nil {
		return old, err
	}
	todo, bad, err := s.changes(ctx, tx, in.Secrets)
	if err != nil {
		return old, err
	}
	if bad = append(s.refused(in.Value, old, append(slices.Clone(diff), old.Unread...)), bad...); len(bad) > 0 {
		return old, bad
	}
	next := row{tag: newTag(), was: r.tag, mark: in.Mark, who: who, at: now()}
	if len(old.Unread) == 0 && !news(r, diff, todo) { // what nobody could read has its default from now on
		next.who, next.at = r.who, r.at
	}
	body, err := json.Marshal(in.Value)
	if err != nil {
		return old, err
	}
	return s.write(ctx, tx, who, r, next, old, in.Value, body, diff, todo)
}

// Change changes one thing in the section as it is now, for a switch that saves
// by itself: two people with two switches never get in each other's way. When it
// changes nothing, the tag stays. What this version cannot read stays as it is stored, and
// in [Stored.Invalid], unless do has changed it or it lies in seen: the paths that a
// person has had on the page, such as "[a]" for one machine of a map. There the value that
// was shown counts from now on, also when it is the default. A section that nobody can read
// any of is [ErrInvalid]: a Set of all of it repairs that, and [Section.Repair] on the server.
func (s *Section[T]) Change(ctx context.Context, tx *sqlitestore.Tx, who string, do func(*T) error, seen ...string) (Stored[T], error) {
	r, err := s.stored(ctx, tx)
	if err != nil {
		return Stored[T]{}, err
	}
	old, err := s.read(ctx, tx, r)
	if err != nil {
		return old, err
	}
	if old.whole { // a switch would save the defaults of all other fields unseen
		return old, &InvalidError{Section: s.Name, Fields: old.Invalid}
	}
	next, _, err := s.decode(r.body) // of its own, so that old stays what it was
	if err != nil {
		return old, err
	}
	if e := do(&next); e != nil {
		return old, e
	}
	diff, err := s.differences(old.Value, next)
	if err != nil {
		return old, err
	}
	for _, at := range old.Unread {
		if slices.ContainsFunc(seen, func(p string) bool { return touches(p, at) }) {
			diff = append(diff, at)
		}
	}
	if bad := s.refused(next, old, diff); len(bad) > 0 {
		return old, bad
	}
	body, err := json.Marshal(next)
	if err != nil {
		return old, err
	}
	body = asStored(reflect.TypeFor[T](), body, []byte(r.body), "", old.Unread, diff)
	return s.replace(ctx, tx, who, r, old, next, body, diff, nil)
}

// Repair is [Section.Change] for a command on the server. Where nobody can read any of the
// section, do begins with the defaults, and all of them are saved: whoever has shut themselves
// out needs it then most, and there is no page on which they could see the rest.
// [Stored.Changed] has "body" then, for all of the section. seen are the paths that the command
// is about: one that nobody can read counts as changed also when do gives it its default.
func (s *Section[T]) Repair(ctx context.Context, tx *sqlitestore.Tx, who string, do func(*T) error, seen ...string) (Stored[T], error) {
	st, err := s.Change(ctx, tx, who, do, seen...)
	if !st.whole || !errors.Is(err, ErrInvalid) {
		return st, err
	}
	v := s.fresh()
	if err := do(&v); err != nil {
		return st, err
	}
	return s.Set(ctx, tx, who, Input[T]{Tag: st.Tag, Value: v})
}

// refused is what Check has against a value, but for what was wrong before and is
// not touched. A stricter version must not keep a person from saving another field,
// nor from repairing one wrong value beside the next. diff has the fields of another type
// too when they have their default from here on.
func (s *Section[T]) refused(v T, old Stored[T], diff []string) errcode.FieldErrors {
	return slices.DeleteFunc(s.check(v), func(f finding) bool {
		return !old.isNew && len(f.restsOn) > 0 && !slices.ContainsFunc(f.restsOn, func(on string) bool {
			return !has(reflect.TypeFor[T](), on) || slices.ContainsFunc(diff, func(d string) bool { return touches(d, on) })
		})
	}).fields()
}

// news says whether a save has anything for the section.
func news(r row, diff []string, todo []secretRow) bool {
	return len(diff) > 0 || len(todo) > 0 || r.isNew || r.offered.Valid
}

// replace is for a save that no page has sent, so it needs no tag when it has nothing.
func (s *Section[T]) replace(ctx context.Context, tx *sqlitestore.Tx, who string, r row, old Stored[T], v T, body []byte, diff []string, todo []secretRow) (Stored[T], error) {
	if !news(r, diff, todo) {
		return old, nil
	}
	return s.write(ctx, tx, who, r, row{tag: newTag(), was: r.tag, who: who, at: now()}, old, v, body, diff, todo)
}

// write saves next in the place of r, with body, which reads as v.
func (s *Section[T]) write(ctx context.Context, tx *sqlitestore.Tx, who string, r, next row, old Stored[T], v T, body []byte, diff []string, todo []secretRow) (Stored[T], error) {
	_, still, err := s.decode(string(body))
	if err != nil {
		return old, err
	}
	for _, at := range old.Unread {
		// From here on it has its default, and nothing else says so.
		if !slices.ContainsFunc(still, func(f errcode.Field) bool { return f.Path == at }) && !slices.ContainsFunc(diff, func(d string) bool { return touches(d, at) }) {
			diff = append(diff, at)
		}
	}
	next.body = string(body)
	diff, err = s.put(ctx, tx, who, r, next, old.Secrets, diff, todo)
	if err != nil {
		return old, err
	}
	st, err := s.read(ctx, tx, next)
	if err != nil {
		return st, err
	}
	if lost, e := s.differences(v, st.Value); e != nil || len(lost) > 0 {
		return old, errors.Join(fmt.Errorf("settings: section %q: %q does not come back from its JSON as it was", s.Name, lost), e)
	}
	st.Changed = diff
	return st, nil
}

// put writes a section with its secrets and its line in the history, and returns
// all that has changed.
func (s *Section[T]) put(ctx context.Context, tx *sqlitestore.Tx, who string, before, next row, have map[string]SecretState, diff []string, todo []secretRow) ([]string, error) {
	err := next.put(ctx, tx, s.Name)
	for _, c := range todo {
		if err == nil {
			err = c.put(ctx, tx, s.Name)
		}
		diff = append(diff, "secrets."+c.name)
	}
	if err != nil {
		return nil, err
	}
	kept, err := s.kept(before.body, next.body, have, todo)
	if err == nil {
		err = note(ctx, tx, who, s.Name, append(slices.Clone(diff), kept...))
	}
	if err == nil {
		_, err = tx.Changed(ctx, partName+"."+s.Name)
	}
	return diff, err
}

// kept names the secrets that go on with what they were not given for. The
// history says so.
func (s *Section[T]) kept(before, after string, have map[string]SecretState, todo []secretRow) (all []string, err error) {
	for _, x := range s.Secrets {
		if have[x.Name] != Usable || slices.ContainsFunc(todo, func(c secretRow) bool { return c.name == x.Name }) {
			continue
		}
		same, e := s.same(x, before, after)
		if err = errors.Join(err, e); !same {
			all = append(all, "secrets."+x.Name+" (kept)")
		}
	}
	return all, err
}

// bind looks at the section when the app starts.
func (s *Section[T]) bind(seal *sealed.Sealer, bounds Bounds) error {
	if !goodName(s.Name) {
		return fmt.Errorf("%q is no name for a section: lower case letters, digits and _", s.Name)
	}
	if len(s.Secrets) > 0 && seal == nil {
		return fmt.Errorf("the section %q has secrets and there is no sealer", s.Name)
	}
	s.seal, s.bounds = seal, bounds
	v := s.fresh()
	fields, err := fieldsOf(v)
	if err != nil {
		return fmt.Errorf("section %q: %w", s.Name, err)
	}
	for i, x := range s.Secrets {
		if slices.ContainsFunc(s.Secrets[:i], func(o Secret) bool { return o.Name == x.Name }) {
			return fmt.Errorf("section %q has two secrets %q", s.Name, x.Name)
		}
		if err := x.fits(fields); err != nil {
			return fmt.Errorf("section %q: %w", s.Name, err)
		}
	}
	// Else nobody could save another field before this one is right.
	if bad := s.check(v).fields(); len(bad) > 0 {
		return fmt.Errorf("section %q: Check refuses the default: %s", s.Name, paths(bad))
	}
	return nil
}

func paths(bad errcode.FieldErrors) string {
	all := make([]string, len(bad))
	for i, f := range bad {
		all[i] = f.Path + " " + string(f.Code)
	}
	return strings.Join(all, ", ")
}

// give returns what an exported file gets: the values as this version reads them, without
// a field it no longer has, and the names of the secrets there are.
func (s *Section[T]) give(ctx context.Context, q sqlitestore.Queryer) (body []byte, had []string, err error) {
	r, err := s.stored(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	have, err := s.states(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	for _, x := range s.Secrets {
		if have[x.Name] != NotSet {
			had = append(had, x.Name)
		}
	}
	if r.isNew {
		return nil, had, nil
	}
	v, bad, err := s.decode(r.body)
	if err != nil {
		return nil, nil, err
	}
	// The default of what nobody can read would go out as if somebody had chosen it.
	if s.broken(r.body, bad) {
		return nil, had, nil
	}
	if body, err = json.Marshal(v); err != nil {
		return nil, nil, err
	}
	var unread []string
	for _, f := range bad {
		unread = append(unread, f.Path)
	}
	return without(reflect.TypeFor[T](), body, unread, ""), had, nil
}

// taken is what an import did with a section.
type taken struct {
	unknown        int
	again, changed []string
}

// take puts the body of an exported section in the place of the stored one. A
// secret that was given for something else has to be given again, and so has one that
// only the other side had.
func (s *Section[T]) take(ctx context.Context, tx *sqlitestore.Tx, who string, body []byte, had []string) (t taken, err error) {
	r, err := s.stored(ctx, tx)
	if err != nil {
		return t, err
	}
	old, err := s.read(ctx, tx, r)
	if err != nil {
		return t, err
	}
	// A file of the same steps leaves out only what nobody could read there: that stays here.
	today, _, err := s.decode(r.body) // of its own, so that old stays what it was
	if err != nil {
		return t, err
	}
	v, bad, err := s.decodeOver(today, string(body))
	if err != nil {
		return t, err
	}
	diff, err := s.differences(old.Value, v)
	if err != nil {
		return t, err
	}
	// As with a Set, what was wrong before and is not touched keeps nobody.
	bad = slices.DeleteFunc(bad, func(f errcode.Field) bool { return slices.Contains(old.Unread, f.Path) })
	if bad = append(bad, s.refused(v, old, append(slices.Clone(diff), old.Unread...))...); len(bad) > 0 {
		for i := range bad {
			bad[i].Path = Join(s.Name, bad[i].Path)
		}
		return t, bad
	}
	if t.unknown, err = unknownFields[T](body); err != nil {
		return t, err
	}
	todo, again, err := s.missing(r.body, string(body), old.Secrets, had)
	if err != nil {
		return t, err
	}
	t.again = again
	own, err := json.Marshal(v)
	if err != nil {
		return t, err
	}
	st, err := s.replace(ctx, tx, who, r, old, v, own, diff, todo)
	t.changed = st.Changed
	return t, err
}

// missing are the secrets that a person has to give again after an import, and the rows
// that say so where none does yet.
func (s *Section[T]) missing(before, after string, have map[string]SecretState, had []string) (todo []secretRow, again []string, err error) {
	for _, x := range s.Secrets {
		same, e := s.same(x, before, after)
		if err = errors.Join(err, e); have[x.Name] == Usable && same || have[x.Name] == NotSet && !slices.Contains(had, x.Name) {
			continue
		}
		again = append(again, s.Name+"."+x.Name)
		if have[x.Name] != Again {
			todo = append(todo, secretRow{name: x.Name, binding: newBinding(), at: now()})
		}
	}
	return todo, again, err
}

func unknownFields[T any](body []byte) (n int, err error) {
	fields := fieldTypes(reflect.TypeFor[T]())
	var in map[string]json.RawMessage
	if err := json.Unmarshal(body, &in); err != nil {
		return 0, errcode.FieldErrors{{Path: "body", Code: errcode.FieldMalformed}}
	}
	for name := range in {
		if _, is := fields[name]; fields != nil && !is {
			n++
		}
	}
	return n, nil
}
