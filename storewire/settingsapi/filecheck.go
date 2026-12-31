package settingsapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
)

// CheckedFile is what would come of a file of settings. Its fields have the paths with which a
// refused import names them, such as mail.port, and its warnings say what the new values
// delete, once somebody has confirmed them.
type CheckedFile struct {
	Imported
	httpwire.Checked
	// After is each section that would change, with the values it would have.
	After map[string]json.RawMessage `json:"after"`
	// Tables are the tables that would change.
	Tables []ChangedTable `json:"tables"`
}

// ChangedTable says how much of a table of the app would change, such as its connections. A
// row that would have another value counts in both.
type ChangedTable struct {
	Name string `json:"name"`
	// Removed are the rows of now that would not be there as they are.
	Removed Count `json:"removed"`
	// Added are the rows that are not there now.
	Added Count `json:"added"`
}

// errOnlyChecked takes back what a check has brought in.
var errOnlyChecked = errors.New("settingsapi: this was a check")

func (s *Set) checkRow(row, path string, of *httpwire.Endpoint) httpwire.Endpoint {
	access := of.Access
	access.RecentAuth = 0
	return httpwire.Endpoint{
		Name: row + "import.check", Method: http.MethodPost, Path: path + "import/check", Access: access, Adapter: adapterName, Owners: of.Owners, RequestTypes: of.RequestTypes, MaxBody: of.MaxBody,
		Summary:     "Say what a file of settings would change",
		Description: "Takes the file that " + of.Name + " takes, and saves nothing. It answers what would change, with the values that each section would have, what would be refused, what the new values delete, and which secrets somebody has to type. It asks for the right to read each section beside the right to save it.",
		Response:    reflect.TypeFor[CheckedFile](), Codes: of.Codes, Reasons: of.Reasons,
	}
}

func (s *Set) checkFile(ctx context.Context, c httpwire.NoParts) (out CheckedFile, err error) {
	if err = s.hasAll(ctx, s.saveFile); err == nil {
		err = s.hasAll(ctx, s.readFile)
	}
	if err != nil {
		return out, err
	}
	if s.Read.Scope != s.Save.Scope && (s.May == nil || !s.May(ctx, s.Read.Scope)) {
		return out, rightMissing("a check answers what is stored, for which you need the right ", s.Read.Scope)
	}
	b, err := io.ReadAll(c.Upload)
	if err == nil {
		b, err = s.ofToday(ctx, b)
	}
	if err != nil {
		return out, err
	}
	db, err := s.File()
	if err != nil {
		return out, err
	}
	err = db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		if out, err = s.tryFile(ctx, within{db, tx}, b); err != nil {
			return err
		}
		return errOnlyChecked
	})
	if errors.Is(err, errOnlyChecked) {
		err = nil
	}
	return out, err
}

// within is the file of the store as a save sees it.
type within struct {
	*sqlitestore.DB
	tx *sqlitestore.Tx
}

func (w within) Read(ctx context.Context, do func(context.Context, *sqlitestore.Tx) error) error {
	return do(ctx, w.tx)
}

// tryFile brings the file b in and says what has changed. The caller takes it back.
func (s *Set) tryFile(ctx context.Context, in within, b []byte) (CheckedFile, error) {
	out := CheckedFile{After: map[string]json.RawMessage{}, Tables: []ChangedTable{}}
	out.Imported, out.Fields, out.Warnings = nothingYet(), map[string]httpwire.CheckedField{}, []httpwire.CheckedWarning{}
	was, err := s.tables(ctx, in)
	if err != nil {
		return out, err
	}
	before, err := s.before(ctx, in.tx)
	if err != nil {
		return out, err
	}
	rep, err := s.fromFile(ctx, in.tx, s.without(ctx, s.maySave), b)
	if err != nil {
		err = out.refuse(err)
		return out, err
	}
	out.Imported = s.cameOf(&rep)
	for i, p := range s.sections {
		if !slices.Contains(rep.Sections, p.name) {
			continue
		}
		err = out.judge(ctx, in.tx, p, before[i])
		if err != nil {
			return out, err
		}
	}
	now, err := s.tables(ctx, in)
	for _, t := range s.Tables {
		if c := changedTable(t.Name, was[t.Name], now[t.Name]); c.Removed+c.Added > 0 {
			out.Tables = append(out.Tables, c)
		}
	}
	return out, err
}

// judge says of a section that the file has changed what it would be, what is refused in it and
// what it deletes.
func (c *CheckedFile) judge(ctx context.Context, tx *sqlitestore.Tx, p *sectionPart, before any) error {
	if len(c.Changed[p.name]) > 0 {
		v, err := p.view(ctx, tx)
		if err == nil {
			c.After[p.name], err = json.Marshal(v.FieldByName("Value").Interface())
		}
		if err != nil {
			return err
		}
	}
	if err := p.imported(ctx, tx, before, nil); err != nil {
		return c.refuse(err)
	}
	gone, err := p.losing(ctx, tx, before)
	c.Warnings = append(c.Warnings, gone...)
	return err
}

// refuse takes over the fields of a refusal, and answers an error that names none.
func (c *CheckedFile) refuse(err error) error {
	e, is := errors.AsType[*httpwire.Error](err)
	if !is || len(e.Fields) == 0 {
		return err
	}
	for _, f := range e.Fields {
		c.Fields[f.Path] = httpwire.CheckedField{Code: f.Code, Range: faultOf(f).Range}
	}
	return nil
}

// tables are the rows of the app's tables, as a file has them.
func (s *Set) tables(ctx context.Context, in within) (map[string][]json.RawMessage, error) {
	var file struct {
		Tables map[string][]json.RawMessage `json:"tables"`
	}
	b, err := s.Settings.Export(ctx, in, s.gives())
	if err == nil {
		err = json.Unmarshal(b, &file)
	}
	return file.Tables, err
}

// changedTable compares the rows without their order.
func changedTable(name string, was, now []json.RawMessage) ChangedTable {
	left := map[string]int{}
	for _, r := range was {
		left[string(r)]++
	}
	c := ChangedTable{Name: name}
	for _, r := range now {
		if left[string(r)] > 0 {
			left[string(r)]--
			continue
		}
		c.Added++
	}
	for _, n := range left {
		c.Removed += Count(n)
	}
	return c
}
