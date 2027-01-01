// Package settings keeps the settings of an app in a file of its store.
//
// Values that a person saves with one button are a [Section], a struct of the
// app. A section is changed inside the app's own save, so what follows from a
// setting is saved together with it or not at all. Secrets are sealed, are never
// given to a page, and stay out of a backup.
package settings

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
)

// partName is the name of the part, and how its tables begin.
const partName = "settings"

const tables = `
create table settings_sections(name text primary key, body text not null, tag text not null, was text not null, mark text not null, who text not null, at int not null, offered text) strict, without rowid;
create table settings_secrets(section text not null, name text not null, binding int not null, text text, at int not null, primary key(section, name)) strict, without rowid;
create table settings_unsaved(one int not null primary key check(one = 1), tag text not null) strict;
insert into settings_unsaved values(1, hex(randomblob(13)));
create table settings_changes(id integer primary key autoincrement, at int not null, who text not null, section text not null, fields text not null) strict;`

// ErrConfig says that the program describes its sections in a way that cannot work.
var ErrConfig = errors.New("settings: the configuration is wrong")

// ErrStale says that somebody else has saved the section since the page was
// loaded. Nothing was changed.
var ErrStale = errors.New("settings: this was saved elsewhere in the meantime")

// Definition is a [Section] of any type.
type Definition interface {
	bind(*sealed.Sealer, Bounds) error
	about() about
	stored(ctx context.Context, q sqlitestore.Queryer) (row, error)
	give(ctx context.Context, q sqlitestore.Queryer) (body []byte, had []string, err error)
	take(ctx context.Context, tx *sqlitestore.Tx, who string, body []byte, had []string) (taken, error)
	same(s Secret, a, b string) (bool, error)
	offer(ctx context.Context, tx *sqlitestore.Tx, today row, body string, had []string) (again []string, err error)
	invalid(ctx context.Context, q sqlitestore.Queryer) (errcode.FieldErrors, error)
	line(ctx context.Context, q sqlitestore.Queryer) (string, error)
}

type about struct {
	name    string
	local   bool
	secrets []Secret
}

// Settings are all sections in one file of a store.
type Settings struct {
	app      string
	sections []Definition
	without  []string // of [Settings.Without]
	bounded  bool
	since    *firstSeen
}

// Bounds answers the fields of a value that its types do not take, such as a number of days
// beyond the least and the most of its type, by the paths of [Section.Check].
type Bounds func(v any) (errcode.FieldErrors, error)

// New puts the sections together. app is the app's name, "notes", which an exported
// file has, so that no other app takes it. The sealer seals their secrets. bounds is what the
// types of the sections say, httpwire.FieldsRefused for those that a page sends: what is
// stored is held to it as a save is, since an update can have moved a limit. It is nil for
// types that say nothing. A section
// belongs to one store: a second store, such as that of another test, needs
// sections of its own.
func New(app string, s *sealed.Sealer, bounds Bounds, sections ...Definition) (*Settings, error) {
	if app == "" {
		return nil, fmt.Errorf("%w: the app has no name", ErrConfig)
	}
	var names []string
	for _, d := range sections {
		if err := d.bind(s, bounds); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrConfig, err)
		}
		n := d.about().name
		if slices.Contains(names, n) {
			return nil, fmt.Errorf("%w: two sections are named %q", ErrConfig, n)
		}
		names = append(names, n)
	}
	return &Settings{app: app, sections: sections, bounded: bounds != nil, since: &firstSeen{at: map[string]time.Time{}}}, nil
}

// Bounded reports that [New] was given what the types say. A library that puts calls over
// the settings can refuse at the start of the app where it was not.
func (s *Settings) Bounded() bool { return s.bounded }

// Names returns the names of the sections, as they were given to [New]. A library that
// puts calls over them can refuse at the start of the app when one is forgotten.
func (s *Settings) Names() []string {
	names := make([]string, len(s.sections))
	for i, d := range s.sections {
		names[i] = d.about().name
	}
	return names
}

// Without returns the settings for an export or an import by somebody who may not see or
// save these sections. [Settings.Export] leaves them out. [Settings.Import] leaves them as
// they are, offers nothing of the file for them, and names those that it had in
// [Report.Kept]. Both fail for a name that no section has, since a misspelt one would let
// the section through. For everything else it is as before.
func (s *Settings) Without(names ...string) *Settings {
	w := *s
	w.without = slices.Concat(s.without, names)
	return &w
}

// moving returns the sections that an export or an import is about.
func (s *Settings) moving() ([]Definition, error) {
	for _, name := range s.without {
		if !slices.Contains(s.Names(), name) {
			return nil, fmt.Errorf("%w: no section is named %q", ErrConfig, name)
		}
	}
	return slices.DeleteFunc(slices.Clone(s.sections), func(d Definition) bool { return slices.Contains(s.without, d.about().name) }), nil
}

// Part is the tables of the settings, for the app's file.
func (s *Settings) Part() sqlitestore.Part {
	return sqlitestore.Part{
		Name:     partName,
		Steps:    []sqlitestore.Step{{SQL: tables}},
		Secret:   []string{"settings_secrets.text"},
		Sealed:   []string{"settings_secrets.text"},
		Restored: func(ctx context.Context, today, tx *sqlitestore.Tx) error { return s.takeOver(ctx, today, tx, true) },
		WentBack: func(ctx context.Context, today, tx *sqlitestore.Tx) error { return s.takeOver(ctx, today, tx, false) },
	}
}

// takeOver runs after a restore and after going back. A page that was loaded
// before has to load again; what belongs to this installation stays as it is
// today; and a secret of today stays where it was given for the same.
func (s *Settings) takeOver(ctx context.Context, today, tx *sqlitestore.Tx, restored bool) error {
	if _, err := tx.ExecContext(ctx, "update settings_unsaved set tag = ?", newTag()); err != nil {
		return err
	}
	for _, d := range s.sections {
		if err := takeOne(ctx, today, tx, d, restored); err != nil {
			return err
		}
	}
	return nil
}

func takeOne(ctx context.Context, today, tx *sqlitestore.Tx, d Definition, restored bool) error {
	_, err := tx.ExecContext(ctx, "update settings_sections set tag = ?, was = '', mark = '' where name = ?", newTag(), d.about().name)
	now := row{isNew: true}
	if err == nil && today != nil {
		now, err = d.stored(ctx, today)
	}
	if err == nil && d.about().local {
		err = takeLocal(ctx, tx, d, now, restored, today != nil)
	}
	if err == nil && today != nil {
		err = takeSecrets(ctx, today, tx, d, now, restored)
	}
	return err
}

// takeLocal keeps what belongs to this installation. The values of a backup are only
// offered: with a mail server of its own, whoever made the backup would get the next
// link for a new password.
func takeLocal(ctx context.Context, tx *sqlitestore.Tx, d Definition, now row, restored, known bool) error {
	then, err := d.stored(ctx, tx)
	if err != nil {
		return err
	}
	if restored && !then.isNew {
		_, err = d.offer(ctx, tx, now, then.body, nil)
		if _, open := errors.AsType[errcode.FieldErrors](err); !open {
			return err
		}
		known = true // what cannot even be offered does not hold either
	}
	if !now.isNew || now.offered.Valid {
		now.anew()
		return now.put(ctx, tx, d.about().name)
	}
	if known { // today nobody has saved it
		_, err = tx.ExecContext(ctx, "delete from settings_sections where name = ?1; delete from settings_secrets where section = ?1", d.about().name)
	}
	return err
}

func takeSecrets(ctx context.Context, today, tx *sqlitestore.Tx, d Definition, now row, restored bool) error {
	then, err := d.stored(ctx, tx)
	if err != nil {
		return err
	}
	// What belongs to this installation has the secrets of today and no others. Beside an
	// offer for a section nobody has saved, those of the backup say which ones there were.
	all := d.about().local && (!restored || !now.isNew)
	for _, s := range d.about().secrets {
		same, err := d.same(s, now.body, then.body)
		if err != nil {
			return err
		}
		if err := takeSecret(ctx, today, tx, d.about().name, s.Name, same || all, all); err != nil {
			return err
		}
	}
	return nil
}

// newTag is new for each save, and never one from before a restore.
func newTag() string { return rand.Text() }

func now() int64 { return time.Now().UnixMilli() }

// Invalid returns, by the name of the section, the stored values this version no
// longer takes. The app decides what it stops until a person has looked.
func (s *Settings) Invalid(ctx context.Context, q sqlitestore.Queryer) (map[string]errcode.FieldErrors, error) {
	all := map[string]errcode.FieldErrors{}
	for _, d := range s.sections {
		bad, err := d.invalid(ctx, q)
		if err != nil {
			return nil, err
		}
		if len(bad) > 0 {
			all[d.about().name] = bad
		}
	}
	return all, nil
}

// goodName is a name that can stand in a path and in a kind.
func goodName(s string) bool {
	return s != "" && s[0] >= 'a' && s[0] <= 'z' && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789_") == ""
}
