package settingsapi

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/slogx"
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

// PanicError says that a function of the app has panicked during an import.
type PanicError struct {
	// Attrs are what a log may say of it: its type and where it was, never its value.
	Attrs []slog.Attr
}

func (*PanicError) Error() string { return "settingsapi: a function of the app has panicked" }

var errNoSet = errors.New("settingsapi: the row with this Importer is in no set")

// May refuses a caller who has not all the rights that a file asks for. What a file deletes
// without its RemoveRight is refused by Import. Whether the sign-in of a person is recent
// enough for that, neither of them knows: give your call an access that asks for it.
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

// importEnds is the time an import has once the file is read. It waits for its turn in it,
// and nobody who went away ends it.
const importEnds = 5 * time.Minute

// Import saves the file that read returns as the call for a file does, with the set's own
// Saving, rules and Landed. read is given what [settings.Settings.Export] needs. It works
// after the end of the call too: ctx then has the values of the call's, for the name in the
// history and for the rights, which are asked for once more when the file is read. A key brings
// nothing in that deletes something (RemoveAction); whether the sign-in of a person is recent
// enough for it, the call has to ask before. The error
// is a [RefusedError] when the app does not take the file, and a [PanicError] when a function
// of the app has panicked. Beside an error the answer has Sections when they are saved all
// the same, and only Landed has failed. With [sqlitestore.ErrUnknown] nobody knows whether
// they are.
func (i *Importer) Import(ctx context.Context, read func(ctx context.Context, s *settings.Settings, tables map[string]settings.GiveRows) ([]byte, error)) (out Imported, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = &PanicError{Attrs: slogx.PanicAttrs(p)}
		}
	}()
	s := i.set
	if s == nil {
		return out, errNoSet
	}
	b, err := read(ctx, s.Settings, s.gives())
	if err != nil {
		return out, err
	}
	saving, end := context.WithTimeout(ctx, importEnds)
	defer end()
	if e := i.May(saving); e != nil { // read can have taken minutes
		return out, refused(e)
	}
	in, err := s.bringIn(saving, b, "", noKey)
	if err != nil {
		return out, refused(err)
	}
	out = in // before land, which can panic
	return out, s.land(ctx)
}

// noKey stands in for the question to a person, which only the call itself can ask.
func noKey(ctx context.Context, action string) error {
	if isKey(ctx) {
		return &httpwire.Error{Code: httpwire.CodePersonRequired, Reason: action, Message: "this file deletes something, which takes a person"}
	}
	return nil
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
