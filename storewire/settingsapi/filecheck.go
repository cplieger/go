package settingsapi

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
)

// CheckedFile is what would come of a file of settings. Its fields have the paths with which a
// refused import names them, such as mail.port. Its warnings say what the new values delete, once
// somebody has confirmed them, and what the rules warn of, with the name of the section.
type CheckedFile struct {
	Imported
	httpwire.Checked
	// After is each section that would change, with the values it would have.
	After map[string]json.RawMessage `json:"after"`
	// Tables are the tables that would change.
	Tables []ChangedTable `json:"tables"`
	// Tag is of the file and of all that it was compared with. Send it with the import, which is
	// refused with stale_version for another file, and when anything has been saved since.
	Tag string `json:"tag"`
}

// ImportQuery is what the import of a file takes beside the file.
type ImportQuery struct {
	// Tag is that of the check whose answer somebody has said yes to.
	Tag FileTag `json:"tag,omitempty"`
}

// FileTag is the Tag of a [CheckedFile].
type FileTag string

// Bytes is the length a tag can have.
func (FileTag) Bytes() (lo, hi int) { return 1, 64 }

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

func checkRow(row, path string, of *httpwire.Endpoint, warns []errcode.Code) httpwire.Endpoint {
	access := of.Access
	access.RecentAuth = 0
	return httpwire.Endpoint{
		Name: row + "import.check", Method: http.MethodPost, Path: path + "import/check", Access: access, Adapter: adapterName, Owners: of.Owners, RequestTypes: of.RequestTypes, MaxBody: of.MaxBody,
		Summary:     "Say what a file of settings would change",
		Description: "Takes the file that " + of.Name + " takes, and saves nothing. It answers what would change, with the values that each section would have, what would be refused, what the new values delete, and which secrets somebody has to type. Where a value deletes something, the import asks for the right, the person or the recent sign-in that the deletion takes, and this call does not say whether the caller has them. It asks for the right to read each section beside the right to save it.",
		Response:    reflect.TypeFor[CheckedFile](), Codes: of.Codes, Reasons: of.Reasons, Warns: warns,
	}
}

func (s *Set) checkFile(ctx context.Context, c httpwire.NoParts) (out CheckedFile, err error) {
	if err = s.hasAll(ctx, s.saveFile); err == nil {
		err = s.hasAll(ctx, s.readFile)
	}
	if err != nil {
		return out, err
	}
	if s.Read.Scope != s.Save.Scope && !s.may(ctx, s.Read.Scope) {
		return out, rightMissing("a check answers what is stored, for which you need the right ", s.Read.Scope)
	}
	sent, err := io.ReadAll(c.Upload)
	if err != nil {
		return out, err
	}
	b, err := s.ofToday(ctx, sent)
	if err != nil {
		return out, err
	}
	db, err := s.File()
	if err != nil {
		return out, err
	}
	err = db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		if out, err = s.tryFile(ctx, within{db, tx}, sent, b); err != nil {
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

// tryFile brings b in, which is the file sent as this version writes it, and says what has
// changed. The caller takes it back.
func (s *Set) tryFile(ctx context.Context, in within, sent, b []byte) (CheckedFile, error) {
	out := CheckedFile{After: map[string]json.RawMessage{}, Tables: []ChangedTable{}}
	out.Imported, out.Fields, out.Warnings = nothingYet(), map[string]httpwire.CheckedField{}, []httpwire.CheckedWarning{}
	tag, err := s.fileTag(ctx, in, sent)
	if err != nil {
		return out, err
	}
	out.Tag = tag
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
	said, err := p.tried(ctx, tx, before)
	if err != nil {
		return c.refuse(err)
	}
	maps.Copy(c.Fields, said.Fields)
	c.Warnings = append(c.Warnings, said.Warnings...)
	return nil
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

// fileTag is of the file that was sent, and of all that the caller could take away as one now.
func (s *Set) fileTag(ctx context.Context, in within, sent []byte) (string, error) {
	b, err := s.without(ctx, s.mayRead).Export(ctx, in, s.gives())
	now, file := sha256.Sum256(b), sha256.Sum256(sent)
	sum := sha256.Sum256(append(now[:], file[:]...))
	return hex.EncodeToString(sum[:16]), err
}

// unchanged refuses a file under the tag of another one, or of a check that something has been
// saved since.
func (s *Set) unchanged(ctx context.Context, tx *sqlitestore.Tx, sent []byte, tag FileTag) error {
	if tag == "" {
		return nil
	}
	db, err := s.File()
	if err != nil {
		return err
	}
	if now, err := s.fileTag(ctx, within{db, tx}, sent); err != nil || now != string(tag) {
		return cmp.Or(err, settings.ErrStale)
	}
	return nil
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
