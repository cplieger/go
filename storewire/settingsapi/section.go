package settingsapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire"
)

// Section gives one section its calls: <set>.<section>.get, .save and
// .save.check. T is what the section holds, S what it takes of secrets, a
// struct with one [httpwire.Secret] for each by the secret's name, or
// [NoSecrets].
type Section[T, S any] struct {
	// Section is the store's, with its own Check and its secrets.
	Section *settings.Section[T]
	// Rule judges what the section's own Check cannot see: another section, the
	// app's rows, whether a secret is there. It reads through q, in the save, in
	// the check and in an import alike, and changes nothing. It runs before Saved,
	// and in an import before the Saved of every section, so it finds the app's rows
	// as they were. was is the section
	// from before, nil when nobody has saved it: q holds the new one already in a
	// save, so compare with was. An error is answered by the section's Codes and
	// Owners.
	Rule func(ctx context.Context, q sqlitestore.Queryer, f *Findings, was *T, now T) error
	// Look looks at what lies outside of the store and can take long, such as whether a file
	// on a share is there. It runs before a save takes its turn, so no other save waits for it,
	// and Rule gets its answer from [Looked]. A check and an import do not run it: a check asks
	// for no recent sign-in, so it must not tell what the server has. An error is answered as
	// one of Rule.
	Look func(ctx context.Context, now T) (any, error)
	// Saved writes what has to be saved in the same step. st.Changed names the
	// fields that are new. Its error takes the whole save back. What can be
	// refused at a field belongs into Rule, since the check does not run Saved.
	Saved func(ctx context.Context, tx *sqlitestore.Tx, st settings.Stored[T]) error
	// Title is what a person calls the section, "Mail", for the document.
	Title string
	// ReadRight and SaveRight are the rights this section asks for in place of
	// the set's, as [httpwire.Access.Scope] names them. The set then needs May.
	// An API key with the right to save may read the section too, since a save
	// sends the tag of the read.
	ReadRight, SaveRight string
	// SaveAccess says who may save it in place of the set's Save, such as only a
	// person who has just signed in. It is for a section that is Local, which a file
	// of settings does not change.
	SaveAccess httpwire.Access
	// Removes names the fields of a save by which something is deleted, such as "days" where
	// a history is kept for a shorter time, and none when nothing is. Such a save asks for
	// what the deletion itself asks for: for RemoveRight, and with a RemoveAction for a
	// person, as [httpwire.RequirePerson] does. At least one of the two is set. The refusal
	// names the fields, and nothing is saved. A file of settings that deletes something asks
	// for the same. A check asks for none of it and warns of each field with [CodeDeletes].
	// was has the defaults while nobody has saved the section. Where the saves are
	// PersonOnly, each of them asks for the action, and each file for the actions of all
	// sections.
	Removes      func(was, now T) []string
	RemoveRight  string
	RemoveAction string
	// RemoveByKey lets an API key with RemoveRight do it as well. A person is still asked for
	// the RemoveAction, so a page that somebody has left open deletes nothing.
	RemoveByKey bool
	// Losses counts what a save deletes by a field that Removes names, so that a check says
	// "212 runs, the oldest from 3 March" before anybody saves. It counts by the condition of
	// the deletion itself, and where it finds none the check does not warn. A check runs while
	// somebody types, so let it count by an index. Everybody who may read the section learns
	// the number, whatever other right the deleted things ask for. It is optional: without it
	// the warning has no number. While the settings are not confirmed, the list of the sections
	// has the same count for each field that Effects names for [Deletes], so name these as
	// Removes does.
	Losses func(ctx context.Context, q sqlitestore.Queryer, now T, field string) (Loss, error)
	// Effects say what the app does by this section that nobody can take back, and by which
	// fields. While nobody has confirmed the settings ([Confirmed]) it does none of that, and a
	// page shows these fields to whoever confirms them. One with Removes has [Deletes].
	Effects []SectionEffect
	// Codes are what the section's own Check, Rule and Saved answer with, those of
	// a field among them. A code that is missing here fails the call.
	Codes []errcode.Code
	// Warns are the codes Rule warns with.
	Warns []errcode.Code
	// Owners answer the errors of Rule and Saved.
	Owners []*httpwire.Owner
	// Importer is given the set that this row is in. It is optional.
	Importer *Importer
	// OwnCalls leaves out the three calls, for a section that the app reads and
	// saves by calls of its own, such as one machine out of a map. It still goes out
	// and comes in with the file, under the same rights and the same Rule.
	OwnCalls bool
}

// Loss is how many things a save deletes, and when the oldest of them began, which is zero
// where nobody knows.
type Loss struct {
	OldestAt time.Time
	Count    int
}

// SectionLoss is a [Loss] by one field, such as "days", or "[nas].hours" in a map. The key of
// a map stands in it as it is, such as "/config".
type SectionLoss struct {
	OldestAt time.Time `json:"oldest_at,omitzero"`
	Field    string    `json:"field"`
	Count    int32     `json:"count"`
}

// Row is a [Section] or an [All].
type Row interface {
	build(s *Set) (part, error)
	rests(ctx context.Context, q sqlitestore.Queryer, all map[Effect]*basis) error
}

// part is what a Row gives a set.
type part struct {
	endpoints []httpwire.Endpoint
	bindings  []httpwire.Binding
	section   *sectionPart // nil on an All
	fits      func() error // asked once all sections are known
}

// sectionPart is a section for the calls over all of them.
type sectionPart struct {
	losses   func(ctx context.Context, q sqlitestore.Queryer) ([]SectionLoss, error)
	state    func(ctx context.Context, q sqlitestore.Queryer) (SectionState, error)
	view     func(ctx context.Context, q sqlitestore.Queryer) (reflect.Value, error)
	before   func(ctx context.Context, q sqlitestore.Queryer) (any, error)
	imported func(ctx context.Context, tx *sqlitestore.Tx, before any, lacks error) error
	// tried is imported for a check: all that stands against the section, what it warns of and
	// what it deletes, with the paths of the file.
	tried func(ctx context.Context, q sqlitestore.Queryer, before any) (httpwire.Checked, error)
	// lacks is why the caller may delete nothing by a file, nil when they may. ask says
	// whether they are a person who may take an action.
	lacks     func(ctx context.Context, ask askPerson) error
	landed    func(ctx context.Context, tx *sqlitestore.Tx, changed []string) error
	viewType  reflect.Type
	name      string
	readRight string
	saveRight string
	save      httpwire.Access // of the save by hand
	codes     []errcode.Code
	warns     []errcode.Code
	owners    []*httpwire.Owner
	local     bool
	person    bool   // no key makes an offer for it
	deletes   bool   // it has the effect
	action    string // what a file asks a person for when it deletes something
}

// askPerson is [httpwire.RequirePerson], or what stands in for it.
type askPerson func(ctx context.Context, action string) error

// reserved are the names of the calls over all sections, which no section takes.
var reserved = []string{"sections", "changes", "export", "import", "all"}

func (s *Section[T, S]) build(set *Set) (part, error) {
	if s.Section == nil {
		return part{}, errors.New("a Section names no section of the store")
	}
	name := s.Section.Name
	if slices.Contains(reserved, name) {
		return part{}, fmt.Errorf("a section cannot be named %q, which is a call over all sections", name)
	}
	if err := cmp.Or(secretsFit[S](s.Section.Secrets), s.goesBack()); err != nil {
		return part{}, fmt.Errorf("section %q: %w", name, err)
	}
	read, err1 := set.asks(set.Read, s.ReadRight)
	saver := set.Save
	if !reflect.ValueOf(s.SaveAccess).IsZero() { // one without a Class is refused by the table
		saver = s.SaveAccess
		if !s.Section.Local || s.SaveRight != "" || saver.Scope != set.Save.Scope && set.May == nil {
			return part{}, fmt.Errorf("section %q: SaveAccess is for a section that is Local, it names the right in place of SaveRight, and for another right than the set's the set needs May", name)
		}
	}
	save, err2 := set.asks(saver, s.SaveRight)
	actions, err3 := s.removing(set, saver)
	effects, err4 := s.effects()
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return part{}, fmt.Errorf("section %q: %w", name, err)
	}
	read = readToSave(read, save)
	title := cmp.Or(s.Title, name)
	row, path := set.Name+"."+name, "/"+set.Name+"/"+name
	owners := both([]*httpwire.Owner{Owner(), storewire.Owner()}, set.Owners, s.Owners)
	codes := s.saveCodes(set)
	out := part{
		endpoints: []httpwire.Endpoint{
			{
				Name: row + ".get", Method: http.MethodGet, Path: path, Access: read, Adapter: adapterName, Owners: owners[:2],
				Summary:     "Read the settings " + title,
				Description: "Answers the section as it is, with the tag for its next save. Of each secret it says how it is, never what it is.",
				Response:    reflect.TypeFor[View[T]](),
			},
			{
				Name: row + ".save", Method: http.MethodPut, Path: path, Access: save, Adapter: adapterName, Owners: owners, IfMatch: true,
				Summary:     "Save the settings " + title,
				Description: "Saves the section whole and answers it as it is then. A secret that is left out or empty stays, and clear removes one.",
				Request:     reflect.TypeFor[Save[T, S]](), Response: reflect.TypeFor[View[T]](),
				Codes: codes, Check: true, Warns: s.warns(), PersonActions: actions, Reasons: reasonsOf(codes),
			},
		},
		bindings: []httpwire.Binding{
			httpwire.Bind(row+".get", func(ctx context.Context, _ httpwire.NoParts) (v View[T], err error) {
				err = set.read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
					v, err = viewed(s.Section.Stored(ctx, tx))
					return err
				})
				return v, err
			}),
			httpwire.Bind(row+".save", func(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, Save[T, S], httpwire.None]) (v View[T], err error) {
				if ctx, err = s.ready(ctx, set, c.Body.Value, c.IfMatch); err != nil {
					return v, err
				}
				err = set.save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
					v, err = viewed(s.put(ctx, tx, set, c.Body, c.IfMatch))
					return err
				})
				return v, err
			}),
			httpwire.BindCheck(row+".save", func(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, Save[T, S], httpwire.None]) (out httpwire.Checked, err error) {
				counts := read.Scope == save.Scope || set.may(ctx, read.Scope)
				reads := counts || slices.Contains(read.Or, save.Scope)
				err = set.read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
					out, err = s.check(ctx, tx, c.Body, reads, counts)
					return err
				})
				return out, err
			}),
		},
		section: &sectionPart{
			name: name, local: s.Section.Local, deletes: slices.ContainsFunc(effects, func(e SectionEffect) bool { return e.Effect == Deletes }), person: s.takesPerson(save), action: s.RemoveAction, readRight: read.Scope, saveRight: save.Scope, save: save, codes: codes, warns: s.warns(), owners: s.Owners, viewType: reflect.TypeFor[View[T]](),
			state: func(ctx context.Context, q sqlitestore.Queryer) (SectionState, error) {
				st, err := s.Section.Stored(ctx, q)
				state := stateOf(name, title, st)
				state.Effects = effects
				return state, err
			},
			losses: s.losses,
			view: func(ctx context.Context, q sqlitestore.Queryer) (reflect.Value, error) {
				st, err := s.Section.Stored(ctx, q)
				return reflect.ValueOf(ViewOf(st)), err
			},
			before:   func(ctx context.Context, q sqlitestore.Queryer) (any, error) { return s.Section.Stored(ctx, q) },
			imported: s.imported,
			tried:    s.tried,
			lacks:    func(ctx context.Context, ask askPerson) error { return s.lacks(ctx, set, ask) },
			landed:   s.landed,
		},
	}
	if s.Importer != nil {
		s.Importer.set = set
	}
	if s.OwnCalls {
		out.endpoints, out.bindings = nil, nil
	}
	return out, nil
}

func (s *Section[T, S]) saveCodes(set *Set) []errcode.Code {
	codes := both([]errcode.Code{httpwire.CodeInvalidBody, settings.FieldOpenSecret}, set.Codes, s.Codes)
	if s.RemoveRight != "" {
		codes = both(codes, []errcode.Code{CodeRightMissing})
	}
	return codes
}

// takesPerson says that a save of the section, or a part of it, is never a key's.
func (s *Section[T, S]) takesPerson(save httpwire.Access) bool {
	return save.PersonOnly || save.Class == httpwire.Session || s.RemoveAction != "" && !s.RemoveByKey
}

// readToSave is read, opened by the right of save as well where a key may save:
// the save sends the tag of the read. A save for persons alone opens nothing,
// since a key with its right cannot make it.
func readToSave(read, save httpwire.Access) httpwire.Access {
	takesKeys := save.Class == httpwire.Key || save.Class == httpwire.Scoped
	if takesKeys && read.Scope != "" && save.Scope != "" && !slices.Contains(read.Scopes(), save.Scope) {
		read.Or = append(slices.Clone(read.Or), save.Scope)
	}
	return read
}

// removing is the actions of the save's row, once what Removes asks for makes sense.
func (s *Section[T, S]) removing(set *Set, saver httpwire.Access) ([]string, error) {
	switch {
	case s.Removes == nil && s.RemoveRight+s.RemoveAction == "" && !s.RemoveByKey && s.Losses == nil:
		return nil, nil
	case s.Removes == nil || s.RemoveRight+s.RemoveAction == "":
		return nil, errors.New("its Removes needs a RemoveRight or a RemoveAction, and these and its Losses need Removes")
	case s.RemoveByKey && (s.RemoveRight == "" || s.RemoveAction == ""):
		return nil, errors.New("its RemoveByKey is for a RemoveAction that a key with the RemoveRight need not take")
	}
	if _, err := set.asks(saver, s.RemoveRight); err != nil {
		return nil, fmt.Errorf("its RemoveRight: %w", err)
	}
	if s.RemoveAction == "" {
		return nil, nil
	}
	return []string{s.RemoveAction}, nil
}

// mayRemove refuses a save that deletes something to who may not delete it. It asks before
// the save, since the guard and May can read a store of their own. The tag holds the save
// to what was compared: under another one it is refused in any case.
func (s *Section[T, S]) mayRemove(ctx context.Context, set *Set, now T, tag string) error {
	if s.Removes == nil {
		return nil
	}
	var was settings.Stored[T]
	err := set.read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		was, err = s.Section.Stored(ctx, tx)
		return err
	})
	if err != nil || was.Tag != tag {
		return err
	}
	if fields := s.deleting(&was, now); len(fields) > 0 {
		return httpwire.AtFields(ctx, s.lacks(ctx, set, httpwire.RequirePerson), fields...)
	}
	return nil
}

type lookedKey struct{}

// Looked is what the Look of the section that is being saved has answered, for its Rule, and
// nil in a check and in an import.
func Looked(ctx context.Context) any {
	l, _ := ctx.Value(lookedKey{}).(looked)
	return l.found
}

// looked is what Look has answered. Its error waits for the turn of Rule: a save that is sent
// again has landed already, and is no failure where the share has gone meanwhile.
type looked struct {
	found any
	err   error
}

// ready is what a save does before its turn.
func (s *Section[T, S]) ready(ctx context.Context, set *Set, now T, tag string) (context.Context, error) {
	if err := s.mayRemove(ctx, set, now, tag); err != nil || s.Look == nil {
		return ctx, err
	}
	found, err := s.Look(ctx, now)
	return context.WithValue(ctx, lookedKey{}, looked{found: found, err: err}), nil
}

// deleting are the fields by which a save deletes something, in the body of a call.
func (s *Section[T, S]) deleting(was *settings.Stored[T], now T) []string {
	fields, _ := s.removed(was, now)
	for i, f := range fields {
		fields[i] = s.told(f)
	}
	return both(fields) // two entries can be told at the same map
}

// removed are the fields by which a save deletes something, as Removes names them: first
// named of its own, then those whose stored value nobody can read any more, since it can have
// been anything.
func (s *Section[T, S]) removed(was *settings.Stored[T], now T) (fields []string, named int) {
	fields = both(s.Removes(was.Value, now))
	named = len(fields)
	unread := slices.Clone(was.Unread)
	for _, f := range was.Invalid { // the app's own Check can say it too, of a value from before
		if f.Code == errcode.FieldMalformed {
			unread = append(unread, f.Path)
		}
	}
	for _, at := range unread {
		if at == "body" { // the store's word for all of it
			at = ""
		}
		if !slices.Contains(fields, at) {
			fields = append(fields, at)
		}
	}
	return fields, named
}

// told is where a refusal and a warning have a field of Removes.
func (*Section[T, S]) told(field string) string {
	return inValue(isForm(reflect.TypeFor[T]()), sayable(field))
}

// losing is what a check warns of: each field by which the save deletes something, and how
// much where counts says so. That takes the right to read, and not only the one to save,
// which opens the read of the section too.
func (s *Section[T, S]) losing(ctx context.Context, q sqlitestore.Queryer, was *settings.Stored[T], now T, counts bool) (all []httpwire.CheckedWarning, err error) {
	fields, named := s.removed(was, now)
	for i, field := range fields {
		w := httpwire.CheckedWarning{Code: CodeDeletes, Field: s.told(field)}
		if counts && s.Losses != nil && i < named {
			lost, err := s.Losses(ctx, q, now, field)
			if err != nil {
				return nil, err
			}
			if lost.Count <= 0 {
				continue
			}
			w.Count, w.OldestAt = lost.count(), lost.OldestAt
		}
		if at := slices.IndexFunc(all, func(o httpwire.CheckedWarning) bool { return o.Field == w.Field }); at >= 0 {
			all[at].Count, all[at].OldestAt = 0, time.Time{} // both can mean the same things
			continue
		}
		all = append(all, w)
	}
	return all, nil
}

func (l Loss) count() int32 { return int32(min(l.Count, math.MaxInt32)) } //nolint:gosec // bounded

// losses is what goes by the values of now once somebody has confirmed them, nil where
// nobody counts it, as for an effect that names no field.
func (s *Section[T, S]) losses(ctx context.Context, q sqlitestore.Queryer) ([]SectionLoss, error) {
	var named []string
	for _, e := range s.Effects {
		if e.Effect == Deletes && len(e.Fields) == 0 {
			return nil, nil
		} else if e.Effect == Deletes {
			named = both(named, e.Fields)
		}
	}
	if s.Losses == nil || len(named) == 0 {
		return nil, nil
	}
	st, err := s.Section.Stored(ctx, q)
	if err != nil {
		return nil, err
	}
	fields, err := readable(&st, named)
	if err != nil {
		return nil, err
	}
	all := []SectionLoss{}
	for _, f := range fields {
		lost, err := s.Losses(ctx, q, st.Value, f)
		if err != nil {
			return nil, err
		}
		if lost.Count > 0 {
			all = append(all, SectionLoss{Field: f, Count: lost.count(), OldestAt: lost.OldestAt})
		}
	}
	return all, nil
}

// readable are fields in each entry of a section, without those whose stored value this
// version cannot read: such a one waits for another value, also after a yes.
func readable[T any](st *settings.Stored[T], fields []string) (all []string, err error) {
	entries, err := entriesOf(st.Value)
	for _, entry := range slices.Sorted(maps.Keys(entries)) {
		for _, f := range fields {
			if !unread(st, entry, f) {
				all = append(all, inEntry(entry, f))
			}
		}
	}
	return all, err
}

// sayable is a path as a refusal can have it. An entry of a map whose key cannot stand in one,
// such as "/config", is told at its map.
func sayable(path string) string {
	for path != "" && !(errcode.Field{Path: settings.Join(valueMember, path), Code: errcode.FieldMalformed}).Valid() {
		path = path[:max(strings.LastIndex(path, "["), 0)]
	}
	return path
}

// lacks is why the caller may delete nothing by this section, nil when they may.
func (s *Section[T, S]) lacks(ctx context.Context, set *Set, ask askPerson) error {
	person, key := s.RemoveAction != "", isKey(ctx)
	if person && key && !s.RemoveByKey { // whatever its rights are
		return ask(ctx, s.RemoveAction)
	}
	if s.RemoveRight != "" && !set.may(ctx, s.RemoveRight) {
		return rightMissing("this deletes something, for which you need the right ", s.RemoveRight)
	}
	if !person || key {
		return nil
	}
	return ask(ctx, s.RemoveAction)
}

// both is all of the lists, each entry once.
func both[E comparable](lists ...[]E) (out []E) {
	for _, l := range lists {
		for _, e := range l {
			if !slices.Contains(out, e) {
				out = append(out, e)
			}
		}
	}
	return out
}

func viewed[T any](st settings.Stored[T], err error) (View[T], error) { return ViewOf(st), err } //nolint:gocritic // the store gives it by value

// put saves body in tx. A repeat of a save that has landed changes nothing.
func (s *Section[T, S]) put(ctx context.Context, tx *sqlitestore.Tx, set *Set, body Save[T, S], tag string) (settings.Stored[T], error) {
	old, err := s.Section.Stored(ctx, tx)
	if err != nil {
		return old, err
	}
	in := s.input(ctx, body, tag)
	st, err := s.Section.Set(ctx, tx, set.Who(ctx), in)
	bad, isBad := errors.AsType[errcode.FieldErrors](err)
	if err != nil && !isBad || st.Repeated {
		return st, err
	}
	// Rule has its say beside the store, as in the check, so that a person reads
	// everything at once.
	f, err := s.judge(ctx, body, &old, after(old.Secrets, in.Secrets, sentSecrets(body.Secrets)), func(f *Findings) error {
		f.store(bad)
		return s.rule(ctx, tx, f, &old, body.Value)
	})
	if err != nil {
		return old, err
	}
	if e := f.Refusal(); e != nil {
		return old, e
	}
	if isBad {
		return old, bad
	}
	if err = s.Shorter(ctx, tx, &old, body.Value); err == nil && s.Saved != nil {
		err = s.Saved(ctx, tx, st)
	}
	if err == nil {
		err = set.noted(ctx, tx, s.Section.Name, st.Changed)
	}
	return st, err
}

// check says what put would refuse. The store looks at the section when all its
// fields are there and of their types, the Rule before that too.
func (s *Section[T, S]) check(ctx context.Context, q sqlitestore.Queryer, body Save[T, S], reads, counts bool) (httpwire.Checked, error) {
	old, err := s.Section.Stored(ctx, q)
	if err != nil {
		return httpwire.Checked{}, err
	}
	in := s.input(ctx, body, "")
	f, err := s.judge(ctx, body, &old, after(old.Secrets, in.Secrets, sentSecrets(body.Secrets)), func(f *Findings) error {
		if !f.of.Unfinished() {
			_, _, e := s.Section.Try(ctx, q, in)
			bad, isBad := errors.AsType[errcode.FieldErrors](e)
			f.store(bad)
			if e != nil && !isBad {
				return e
			}
		}
		return s.rule(ctx, q, f, &old, body.Value)
	})
	if err != nil {
		return httpwire.Checked{}, err
	}
	out, err := f.Answer()
	// Whoever may not read the section would learn from the warnings what is stored.
	if err == nil && s.Removes != nil && reads && !refuses(&out) {
		var losing []httpwire.CheckedWarning
		if losing, err = s.losing(ctx, q, &old, body.Value, counts); err != nil {
			return httpwire.Checked{}, err
		}
		out.Warnings = append(out.Warnings, losing...)
	}
	return out, err
}

// warns are the codes that a check of the section warns with.
func (s *Section[T, S]) warns() []errcode.Code {
	if s.Removes == nil {
		return s.Warns
	}
	return both(s.Warns, []errcode.Code{CodeDeletes})
}

// refuses says that the save would be refused at a field, so it deletes nothing.
func refuses(c *httpwire.Checked) bool {
	for _, f := range c.Fields {
		if f.Code != "" {
			return true
		}
	}
	return false
}

// imported judges the section after an import, with before as it was. lacks is why the
// caller may delete nothing by it.
func (s *Section[T, S]) imported(ctx context.Context, tx *sqlitestore.Tx, before any, lacks error) error {
	old, _ := before.(settings.Stored[T])
	st, err := s.Section.Stored(ctx, tx)
	if err != nil {
		return err
	}
	if lacks != nil {
		if fields := s.deleting(&old, st.Value); len(fields) > 0 {
			for i, f := range fields {
				fields[i] = fileAt(s.Section.Name, f)
			}
			return httpwire.AtFields(ctx, lacks, fields...)
		}
	}
	f, _, err := s.judgeFile(ctx, tx, &old, &st)
	if err != nil {
		return inFile(s.Section.Name, err)
	}
	if err = f.Refusal(); err == nil {
		err = s.Shorter(ctx, tx, &old, st.Value)
	}
	return inFile(s.Section.Name, err)
}

// judgeFile asks the Rule about a section that a file has brought in, and hands on what it warns of.
func (s *Section[T, S]) judgeFile(ctx context.Context, q sqlitestore.Queryer, old, st *settings.Stored[T]) (of *httpwire.Findings, warned []httpwire.CheckedWarning, err error) {
	of, err = s.judge(ctx, Save[T, S]{Value: st.Value}, old, st.Secrets, func(f *Findings) error {
		f.file = true
		defer func() { warned = f.warned }()
		return s.rule(ctx, q, f, old, st.Value)
	})
	return of, warned, err
}

func (s *Section[T, S]) tried(ctx context.Context, q sqlitestore.Queryer, before any) (out httpwire.Checked, err error) {
	old, _ := before.(settings.Stored[T])
	st, err := s.Section.Stored(ctx, q)
	if err != nil {
		return out, err
	}
	f, warned, err := s.judgeFile(ctx, q, &old, &st)
	if err != nil {
		return out, inFile(s.Section.Name, err)
	}
	said, err := f.Answer()
	if err != nil {
		return out, err
	}
	if s.Removes != nil && !refuses(&said) {
		gone, err := s.losing(ctx, q, &old, st.Value, true)
		if err != nil {
			return out, err
		}
		said.Warnings = append(said.Warnings, gone...)
	}
	out.Fields = map[string]httpwire.CheckedField{}
	for at, x := range said.Fields {
		if x.Code != "" { // a value that nobody can choose is no matter here
			out.Fields[fileAt(s.Section.Name, at)] = httpwire.CheckedField{Code: x.Code, Range: x.Range}
		}
	}
	for _, w := range said.Warnings {
		w.Field = fileAt(s.Section.Name, w.Field)
		out.Warnings = append(out.Warnings, w)
	}
	for _, w := range warned {
		w.Field = s.Section.Name
		out.Warnings = append(out.Warnings, w)
	}
	return out, nil
}

// landed saves what follows from a section that an import has taken.
func (s *Section[T, S]) landed(ctx context.Context, tx *sqlitestore.Tx, changed []string) error {
	if s.Saved == nil {
		return nil
	}
	st, err := s.Section.Stored(ctx, tx)
	if err != nil {
		return err
	}
	st.Changed = changed
	return s.Saved(ctx, tx, st)
}

// judge collects what stands against body, with secrets as they are after it.
func (*Section[T, S]) judge(ctx context.Context, body Save[T, S], old *settings.Stored[T], secrets map[string]settings.SecretState, say func(*Findings) error) (*httpwire.Findings, error) {
	var stored *Save[T, S]
	if !old.At.IsZero() {
		stored = &Save[T, S]{Value: old.Value}
	}
	var err error
	of := httpwire.FindingsOf(ctx, stored, body, func(of *httpwire.Findings, _ Save[T, S]) {
		f := &Findings{of: of, secrets: secrets, typed: sentSecrets(body.Secrets), form: isForm(reflect.TypeFor[T]())}
		f.cleared(body.Clear, f.typed)
		for _, name := range body.Clear {
			f.typed = append(f.typed, string(name))
		}
		err = say(f)
	})
	return of, err
}

func (s *Section[T, S]) rule(ctx context.Context, q sqlitestore.Queryer, f *Findings, old *settings.Stored[T], now T) error {
	if l, _ := ctx.Value(lookedKey{}).(looked); l.err != nil {
		return l.err
	}
	if s.Rule == nil {
		return nil
	}
	var was *T
	if !old.At.IsZero() {
		was = &old.Value
	}
	return s.Rule(ctx, q, f, was, now)
}

// input is body for the store. A name in Clear that the section does not know
// is refused at its place, so the store does not hear of it.
func (s *Section[T, S]) input(ctx context.Context, body Save[T, S], tag string) settings.Input[T] {
	in := body.Input(ctx, tag)
	for name := range in.Secrets {
		if !slices.ContainsFunc(s.Section.Secrets, func(x settings.Secret) bool { return x.Name == name }) {
			delete(in.Secrets, name)
		}
	}
	return in
}

// after is how the secrets are after a save that changes those of in, of which
// it sends a new text for sent.
func after(stored map[string]settings.SecretState, in map[string]settings.SecretChange, sent []string) map[string]settings.SecretState {
	out := map[string]settings.SecretState{}
	for name, state := range stored {
		if _, changes := in[name]; changes {
			state = settings.NotSet
		}
		if slices.Contains(sent, name) {
			state = settings.Usable
		}
		out[name] = state
	}
	return out
}

// sentSecrets are the names of the secrets that s holds a text for.
func sentSecrets[S any](s S) (names []string) {
	v := reflect.ValueOf(s)
	for i := range v.NumField() {
		if secretText(v.Field(i)) != "" {
			names = append(names, memberName(v.Type().Field(i)))
		}
	}
	return names
}

// secretsFit reports what keeps S from being the secrets of a section.
func secretsFit[S any](secrets []settings.Secret) error {
	t := reflect.TypeFor[S]()
	if t.Kind() != reflect.Struct {
		return fmt.Errorf("%v is no struct of secrets; a section with none takes NoSecrets", t)
	}
	var has []string
	for f := range t.Fields() {
		if !f.IsExported() || !httpwire.IsSecret(f.Type) {
			return fmt.Errorf("%v.%s is no httpwire.Secret", t, f.Name)
		}
		has = append(has, memberName(f))
	}
	want := make([]string, len(secrets))
	for i, x := range secrets {
		want[i] = x.Name
	}
	slices.Sort(has)
	slices.Sort(want)
	if !slices.Equal(has, want) {
		return fmt.Errorf("%v has the secrets %q and the section %q", t, has, want)
	}
	return nil
}

func memberName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "" {
		return f.Name
	}
	return name
}

// goesBack refuses a section that cannot be sent back as it is answered.
func (s *Section[T, S]) goesBack() error {
	if s.OwnCalls {
		return nil
	}
	if at := pointerIn(reflect.TypeFor[T](), ""); at != "" {
		return fmt.Errorf("the pointer %q is answered as null, and a save that sends that null back is refused: make it a httpwire.Null", at)
	}
	return nil
}

// pointerIn is the first member in t that is a pointer, and "" where there is none. The null of
// an entry in a list or a map is taken.
func pointerIn(t reflect.Type, at string, within ...reflect.Type) string {
	t = opened(t)
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return pointerIn(t.Elem(), at, within...)
	case reflect.Struct:
	default:
		return ""
	}
	if slices.Contains(within, t) {
		return ""
	}
	for f := range t.Fields() {
		if in := pointerAt(f, at, append(within, t)...); in != "" {
			return in
		}
	}
	return ""
}

func pointerAt(f reflect.StructField, at string, within ...reflect.Type) string {
	if f.Tag.Get("json") == "-" || !f.IsExported() && !isPart(f) {
		return ""
	}
	if !isPart(f) {
		at = strings.TrimPrefix(at+"."+memberName(f), ".")
	}
	if f.Type.Kind() == reflect.Pointer {
		if _, is := nullOf(f.Type.Elem()); !is { // the null of a *Null is taken
			return cmp.Or(at, f.Type.String())
		}
	}
	return pointerIn(f.Type, at, within...)
}

// touched reports whether path stands in one of changed, or one of them in it.
func touched(path string, changed []string) bool {
	in := func(at, outer string) bool {
		rest, ok := strings.CutPrefix(at, outer)
		return ok && (rest == "" || rest[0] == '.' || rest[0] == '[')
	}
	return slices.ContainsFunc(changed, func(c string) bool { return in(path, c) || in(c, path) })
}

func cutSecret(path string) (name string, is bool) { return strings.CutPrefix(path, secretsMember+".") }

func entry(list string, i int) string { return list + "[" + strconv.Itoa(i) + "]" }

// inFile is err, a refusal of a section's body, with the paths of a file of
// settings, which begin with the section's name.
func inFile(section string, err error) error {
	e, is := errors.AsType[*httpwire.Error](err)
	if !is {
		return err
	}
	fields := slices.Clone(e.Fields)
	for i, f := range fields {
		fields[i].Path = fileAt(section, f.Path)
	}
	out := *e
	out.Fields = fields
	return &out
}

func fileAt(section, path string) string {
	if at, in := strings.CutPrefix(path, valueMember); in {
		return settings.Join(section, strings.TrimPrefix(at, "."))
	}
	return section + "." + path
}
