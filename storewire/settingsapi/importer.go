package settingsapi

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore/settings"
)

// Importer brings a file of settings into a set without the call for it, such as one that
// is read out of a backup. The zero value is ready: put it into the [Section] of a row, and
// [Adapter] tells it the set.
type Importer struct{ set *Set }

// RefusedError is why the app does not take a file. Nothing of it was saved.
type RefusedError struct {
	Err error
	// Fields are named by their section, such as mail.port. It is empty when the reason is
	// none of a field, and Err has it.
	Fields []Fault
}

func (r *RefusedError) Error() string {
	return "settingsapi: the app does not take the file: " + r.Err.Error()
}

func (r *RefusedError) Unwrap() error { return r.Err }

var errNoSet = errors.New("settingsapi: the row with this Importer is in no set")

// May refuses a caller who could not save by hand what a file changes, as the call for a
// file does.
func (i *Importer) May(ctx context.Context) error {
	s := i.set
	if s == nil {
		return errNoSet
	}
	if s.May != nil && s.Save.Scope != "" {
		if err := s.hasAll(ctx, []string{s.Save.Scope}); err != nil {
			return err
		}
	}
	return s.hasAll(ctx, s.saveFile)
}

// Import saves the file that read returns as the call for a file does, with the set's own
// Saving, rules and Landed. read is given what [settings.Settings.Export] needs. It works
// after the end of the call too: ctx then has the values of the call's, for the name in the
// history and for the rights. The error is a [RefusedError] when the app does not take the file.
// With another error the answer says what is saved all the same: it has Sections then, and
// the app has not taken them over. A panic in a function of the app is an error here.
func (i *Importer) Import(ctx context.Context, read func(ctx context.Context, s *settings.Settings, tables ...string) ([]byte, error)) (out Imported, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("settingsapi: a function of the app has panicked: %v\n%s", p, debug.Stack())
		}
	}()
	s := i.set
	if s == nil {
		return out, errNoSet
	}
	b, err := read(ctx, s.Settings, s.tableNames()...)
	if err != nil {
		return out, err
	}
	in, err := s.bringIn(ctx, b)
	if err != nil {
		return out, refused(err)
	}
	out = in // before land, which can panic
	return out, s.land(ctx)
}

func refused(err error) error {
	e, is := errors.AsType[*httpwire.Error](err)
	bad, isBad := errors.AsType[errcode.FieldErrors](err)
	if !is && !isBad {
		return err
	}
	if is {
		bad = e.Fields
	}
	r := &RefusedError{Err: err}
	for _, f := range bad {
		r.Fields = append(r.Fields, faultOf(f))
	}
	return r
}
