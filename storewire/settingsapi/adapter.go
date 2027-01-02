package settingsapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire"
)

// Set is the settings of one file of the store, and who may do what with them.
type Set struct {
	// Settings are the sections of the file, and Rows has a row for each.
	Settings *settings.Settings
	// File gives the open file, or why it is not open. It is asked for each call.
	File func() (*sqlitestore.DB, error)
	// May says whether whoever makes the call has a right. A set needs it where Read and Save
	// ask for two rights, or a section or a table for another one.
	May func(ctx context.Context, right string) bool
	// Who is the name that stands in the history for whoever makes the call. An API key stands
	// beside its person, "owner@example.org (API key Setup)", since one can have several.
	Who func(ctx context.Context) string
	// Saving is asked first in every write of the set, inside it and before
	// anything is read or written: a save, a save that is sent again, and a file,
	// also one that changes nothing. Its error takes the write back. It is for
	// what has to be true in the moment of the write, such as that the caller is
	// still an owner. It reads with tx and writes nothing. A check does not ask
	// it, nor does a file that this version cannot read, and the app's own calls
	// for a section with OwnCalls ask it themselves.
	Saving func(ctx context.Context, tx *sqlitestore.Tx) error
	// Noted hears of every change of a section, in the same step as the save or the file that
	// makes it, for a log that must not miss one, such as who has changed a trusted proxy.
	// changed are the fields with a new value as the history has them, a secret as
	// "secrets.password", and with " (kept)" behind it where it goes on with another address. It
	// runs after the section's own Saved, and not where nothing has changed. It writes with tx
	// alone, since the write can still be taken back, and its error does that. The app's own
	// calls for a section with OwnCalls write their line themselves.
	Noted func(ctx context.Context, tx *sqlitestore.Tx, section string, changed []string) error
	// Landed runs after each save and each file that is on the disk, before it is
	// answered, so that the app goes by the new values when the page hears of
	// them. It reads what is there now and takes it over, also when that is what
	// the app has already: a save that is sent again runs it again. An error of
	// it, and a panic, is logged and answered as internal_error, and the save
	// stays. One runs at a time. ctx has the values of the call's, does not end
	// with it, and ends after 30 seconds.
	Landed func(ctx context.Context) error
	// Name is the first word of the calls and of their address: "settings", which it is
	// when it is empty, or "signin" for the set of the sign-in. A page finds them by it.
	Name string
	// Read and Save say who may read and who may save.
	Read, Save httpwire.Access
	// Tables are tables of the app that go out and come in with the file.
	Tables []Table
	Rows   []Row
	// Needs is what the app cannot work without, as groups of sections, tables and names
	// of Has: one of each group is enough, such as {"sonarr", "radarr"}. The list of the
	// sections says of which groups nothing is set, for a first start.
	Needs [][]string
	// Has says for a name in Needs that is no section and no table whether the app has it,
	// such as a first machine that joins by itself. It reads with tx, or from memory.
	Has map[string]func(ctx context.Context, tx *sqlitestore.Tx) (bool, error)
	// Codes and Owners are what Saving refuses with: codes of its own, and how the
	// app's errors become codes. Every call that writes publishes them, and a
	// check does with its save's, though it never answers them.
	Codes  []errcode.Code
	Owners []*httpwire.Owner

	sections []*sectionPart
	readAll  []string // the rights that a call over all sections asks for
	readFile []string // those that a file asks for, going out and coming in: see without
	saveFile []string
	confirms []string // those that confirm asks for beside its own
	landing  *sync.Mutex
}

// landingEnds is the time a Landed has.
const landingEnds = 30 * time.Second

// Table is a table of the app that belongs to its settings, such as its
// connections, each with a secret of its own.
type Table struct {
	// Take puts the rows of a file into the table. It writes through tx alone, since a check
	// of a file runs it too and takes everything back.
	Take settings.TakeRows
	// Give says what the rows look like in a file, where the table's own columns would say
	// nothing on another machine, such as the number of a row in another table. Take gets
	// them in that form. Without it the table goes out as it is. It reads with tx alone,
	// since the file can be made of a backup.
	Give settings.GiveRows
	Name string
	// IsSet says for [Set.Needs] whether the table has what the app needs, where that is
	// not simply a row. It is optional, and reads only.
	IsSet func(ctx context.Context, tx *sqlitestore.Tx) (bool, error)
	// ReadRight and SaveRight are the rights that the app's own calls for the
	// table ask for, empty for the set's.
	ReadRight, SaveRight string
}

// ownSet is the name of the set that holds the app's own settings.
const ownSet = "settings"

// adapterName is the adapter's name, which each of its rows carries.
const adapterName = "settingsapi"

// Adapter answers the calls of the sets, for the Adapters of a table. An app has
// one set for each file that holds settings, and most have one.
func Adapter(sets ...Set) (*httpwire.Adapter, error) {
	a := &httpwire.Adapter{Name: adapterName, Specs: codeSpecs()}
	var errs []error
	for i := range sets {
		s := sets[i]
		if err := s.add(a); err != nil {
			errs = append(errs, fmt.Errorf("settingsapi: the set %q: %w", s.Name, err))
		}
	}
	if len(sets) == 0 {
		errs = append(errs, errors.New("settingsapi: Adapter needs a Set"))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return a, nil
}

func (s *Set) add(a *httpwire.Adapter) error {
	if s.Name = cmp.Or(s.Name, ownSet); s.Name != ownSet && s.Name != "signin" {
		return errors.New("its Name is settings or signin, the same in every app, since a page finds the calls by it")
	}
	if s.Settings == nil || s.File == nil || s.Who == nil {
		return errors.New("it needs Settings, File and Who")
	}
	if !s.Settings.Bounded() {
		return errors.New("its Settings do not know what the types say: give httpwire.FieldsRefused to settings.New")
	}
	s.landing = new(sync.Mutex)
	var errs []error
	var parts []part
	for _, r := range s.Rows {
		p, err := r.build(s)
		if errs = append(errs, err); err == nil {
			parts = append(parts, p)
		}
		if p.section != nil {
			s.sections = append(s.sections, p.section)
		}
	}
	errs = append(errs, s.rights(), s.complete(), s.needs())
	for _, p := range parts {
		if p.fits != nil {
			errs = append(errs, p.fits())
		}
	}
	for _, p := range append(parts, s.whole()) {
		a.Endpoints, a.Bindings = append(a.Endpoints, p.endpoints...), append(a.Bindings, p.bindings...)
	}
	a.Areas = append(a.Areas, httpwire.Area{Name: s.Name, Description: "The settings of the app: each section by itself, their history, and all of them as one file."})
	return errors.Join(errs...)
}

// complete refuses a section without a row and a row without its section. The
// file of the settings holds every section: one that has no row would go out and
// come in with no right and no rule in front of it.
func (s *Set) complete() error {
	names := s.Settings.Names()
	var errs []error
	for _, n := range names {
		if s.section(n) == nil {
			errs = append(errs, fmt.Errorf("the section %q has no row; one that the app saves by calls of its own gets a row with OwnCalls", n))
		}
	}
	for _, p := range s.sections {
		if !slices.Contains(names, p.name) {
			errs = append(errs, fmt.Errorf("the row %q has no section in Settings", p.name))
		}
	}
	return errors.Join(errs...)
}

func (s *Set) needs() error {
	var errs []error
	if slices.ContainsFunc(s.Needs, func(group []string) bool { return len(group) == 0 }) {
		errs = append(errs, errors.New("one group of Needs is empty"))
	}
	needed := slices.Concat(s.Needs...)
	named := slices.Concat(s.Settings.Names(), s.tableNames(), slices.Collect(maps.Keys(s.Has)))
	for _, n := range needed {
		if i := slices.Index(named, n); i < 0 || slices.Contains(named[i+1:], n) {
			errs = append(errs, fmt.Errorf("one section, one table or one name of Has has to be %q, which Needs names", n))
		}
	}
	for n, has := range s.Has {
		if has == nil || !slices.Contains(needed, n) {
			errs = append(errs, fmt.Errorf("the name %q of Has is in no group of Needs, or has no function", n))
		}
	}
	return errors.Join(errs...)
}

func (s *Set) table(name string) *Table {
	if i := slices.IndexFunc(s.Tables, func(t Table) bool { return t.Name == name }); i >= 0 {
		return &s.Tables[i]
	}
	return nil
}

// asks is a with right in place of its own, where right is not empty.
func (s *Set) asks(a httpwire.Access, right string) (httpwire.Access, error) {
	if right == "" || right == a.Scope {
		return a, nil
	}
	if a.Scope == "" {
		return a, fmt.Errorf("it asks for the right %q, and the set's calls ask for none", right)
	}
	if s.May == nil {
		return a, fmt.Errorf("it asks for the right %q beside %q, so the set needs May", right, a.Scope)
	}
	a.Scope, a.Or = right, nil
	return a, nil
}

// rights collects what the calls over all sections ask for beside their own right:
// whoever takes a file in can change nothing that they could not save by hand.
func (s *Set) rights() error {
	add := func(all []string, right, own string) []string {
		if right == "" || right == own || slices.Contains(all, right) {
			return all
		}
		return append(all, right)
	}
	var errs []error
	if s.May == nil && s.Read.Scope != s.Save.Scope {
		errs = append(errs, errors.New("Read and Save ask for two rights, so the set needs May: a check says what is stored, and asks whether whoever may save may read it"))
	}
	for _, p := range s.sections {
		s.readAll = add(s.readAll, p.readRight, s.Read.Scope)
		if !p.local {
			s.readFile, s.saveFile = add(s.readFile, p.readRight, s.Read.Scope), add(s.saveFile, p.saveRight, s.Save.Scope)
		}
	}
	for _, t := range s.Tables {
		_, e1 := s.asks(s.Read, t.ReadRight)
		_, e2 := s.asks(s.Save, t.SaveRight)
		if err := errors.Join(e1, e2); err != nil {
			errs = append(errs, fmt.Errorf("the table %q: %w", t.Name, err))
		}
		s.readFile, s.saveFile = add(s.readFile, t.ReadRight, s.Read.Scope), add(s.saveFile, t.SaveRight, s.Save.Scope)
	}
	return errors.Join(errs...)
}

// hasAll refuses a caller who lacks one of rights.
func (s *Set) hasAll(ctx context.Context, rights []string) error {
	for _, r := range rights {
		if !s.May(ctx, r) {
			return rightMissing("some of these settings need the right ", r)
		}
	}
	return nil
}

// without is the settings less each section of this installation that may is false for.
// A file changes none of these by itself, so one without them is whole for whoever
// moves the rest.
func (s *Set) without(ctx context.Context, may func(context.Context, *sectionPart) bool) *settings.Settings {
	var names []string
	for _, p := range s.sections {
		if p.local && !may(ctx, p) {
			names = append(names, p.name)
		}
	}
	return s.Settings.Without(names...)
}

// may is May, which a set can leave out when all of it asks for one right.
func (s *Set) may(ctx context.Context, right string) bool {
	return s.May == nil || s.May(ctx, right)
}

// maySave is false for a key where a person has to save the section, or a part of it, so
// that no key makes them an offer.
func (s *Set) maySave(ctx context.Context, p *sectionPart) bool {
	if p.person && isKey(ctx) {
		return false
	}
	return p.saveRight == "" || p.saveRight == s.Save.Scope || s.May(ctx, p.saveRight)
}

func isKey(ctx context.Context) bool { return httpwire.PrincipalOf(ctx).Kind() == httpwire.ShapeKey }

func (s *Set) mayRead(ctx context.Context, p *sectionPart) bool {
	return p.readRight == s.Read.Scope || s.May(ctx, p.readRight)
}

func (s *Set) read(ctx context.Context, do func(context.Context, *sqlitestore.Tx) error) error {
	db, err := s.File()
	if err != nil {
		return err
	}
	return db.Read(ctx, do)
}

func (s *Set) save(ctx context.Context, do func(context.Context, *sqlitestore.Tx) error) error {
	if err := s.write(ctx, do); err != nil {
		return err
	}
	return s.land(ctx)
}

func (s *Set) write(ctx context.Context, do func(context.Context, *sqlitestore.Tx) error) error {
	db, err := s.File()
	if err != nil {
		return err
	}
	return db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		if s.Saving != nil {
			err = s.Saving(ctx, tx)
		}
		if err == nil {
			err = do(ctx, tx)
		}
		return err
	})
}

// noted tells the app of a change of the section name.
func (s *Set) noted(ctx context.Context, tx *sqlitestore.Tx, name string, changed []string) error {
	if s.Noted == nil || len(changed) == 0 {
		return nil
	}
	return s.Noted(ctx, tx, name, changed)
}

// land lets the app take over what is on the disk.
func (s *Set) land(ctx context.Context) error {
	if s.Landed == nil {
		return nil
	}
	// Two at once could end with the app going by the older save.
	s.landing.Lock()
	defer s.landing.Unlock()
	lctx, end := context.WithTimeout(context.WithoutCancel(ctx), landingEnds)
	defer end()
	if err := s.Landed(lctx); err != nil {
		// Not wrapped: the store's errors are answered as if nothing was saved.
		return fmt.Errorf("settingsapi: the save is on the disk, but the app could not take it over: %v", err) //nolint:errorlint // see above
	}
	return nil
}

// All is the call that answers every section at once, for an app that needs
// them at its start: <set>.all. A is a struct with one [View] for each section,
// by the section's name.
type All[A any] struct{}

func (All[A]) build(set *Set) (part, error) {
	t := reflect.TypeFor[A]()
	if t.Kind() != reflect.Struct {
		return part{}, fmt.Errorf("All takes a struct with a View for each section, not %v", t)
	}
	row := set.Name + ".all"
	return part{
		endpoints: []httpwire.Endpoint{{
			Name: row, Method: http.MethodGet, Path: "/" + set.Name + "/all", Access: set.Read, Adapter: adapterName, Owners: []*httpwire.Owner{Owner(), storewire.Owner()},
			Summary:     "Read all settings",
			Description: "Answers every section with its values, as the calls of each one do. It asks for the right of each.",
			Response:    t, Codes: []errcode.Code{CodeRightMissing}, Reasons: rightReasons,
		}},
		bindings: []httpwire.Binding{httpwire.Bind(row, func(ctx context.Context, _ httpwire.NoParts) (all A, err error) {
			if e := set.hasAll(ctx, set.readAll); e != nil {
				return all, e
			}
			err = set.read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
				return set.fill(ctx, tx, reflect.ValueOf(&all).Elem())
			})
			return all, err
		})},
		fits: func() error { return set.fits(t) },
	}, nil
}

// fits reports what keeps t from holding every section.
func (s *Set) fits(t reflect.Type) error {
	var has []string
	for f := range t.Fields() {
		p := s.section(memberName(f))
		if p == nil || f.Type != p.viewType {
			return fmt.Errorf("%v.%s is no View of a section of that name", t, f.Name)
		}
		has = append(has, p.name)
	}
	for _, p := range s.sections {
		if !slices.Contains(has, p.name) {
			return fmt.Errorf("%v lacks the section %q", t, p.name)
		}
	}
	return nil
}

// fill puts each section into the field of v that has its name.
func (s *Set) fill(ctx context.Context, q sqlitestore.Queryer, v reflect.Value) error {
	for i := range v.NumField() {
		p := s.section(memberName(v.Type().Field(i)))
		view, err := p.view(ctx, q)
		if err != nil {
			return err
		}
		v.Field(i).Set(view)
	}
	return nil
}

func (s *Set) section(name string) *sectionPart {
	if i := slices.IndexFunc(s.sections, func(p *sectionPart) bool { return p.name == name }); i >= 0 {
		return s.sections[i]
	}
	return nil
}
