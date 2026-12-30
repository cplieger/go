package settings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/sqlitestore"
)

// ErrOtherForm says that an exported file is of another app or another version of
// its tables. Its text names the version.
var ErrOtherForm = errors.New("settings: this file is from another version of the app, or from another app")

// file is an exported file.
type file struct {
	Form     int                         `json:"settings_file"`
	App      string                      `json:"app"`
	Version  string                      `json:"version"`
	Steps    map[string]string           `json:"steps"`
	Sections map[string]json.RawMessage  `json:"sections"`
	Secrets  map[string][]string         `json:"secrets,omitempty"` // which ones were given, never one of them
	Tables   map[string][]map[string]any `json:"tables,omitempty"`
}

const form = 1

// Source has the settings: the app's own file, a [sqlitestore.DB], or that file in a backup,
// a [sqlitestore.InBackup].
type Source interface {
	Read(ctx context.Context, do func(ctx context.Context, tx *sqlitestore.Tx) error) error
	LeavesOut(table string) (rows bool, columns []string)
}

// Export writes the sections, and the tables of the app that belong to its
// settings, such as its connections, as one JSON text. No secret is in it, only which
// ones there were: the columns a backup leaves out are missing here too.
func (s *Settings) Export(ctx context.Context, from Source, tables ...string) ([]byte, error) {
	f := file{Form: form, App: s.app, Sections: map[string]json.RawMessage{}, Secrets: map[string][]string{}, Tables: map[string][]map[string]any{}}
	sections, err := s.moving()
	if err != nil {
		return nil, err
	}
	err = from.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		if err := f.stand(ctx, tx); err != nil {
			return err
		}
		if err := f.read(ctx, tx, sections); err != nil {
			return err
		}
		for _, t := range tables {
			// The name exactly as it was declared: what stays out is known by it.
			_, there, err := sqlitestore.One(ctx, tx, text1, "select name from sqlite_schema where type = 'table' and name = ?", t)
			rows, secret := from.LeavesOut(t)
			if err != nil || !there || rows || strings.HasPrefix(t, partName+"_") {
				return errors.Join(fmt.Errorf("settings: the table %q does not go out with the settings", t), err)
			}
			if f.Tables[t], err = tableRows(ctx, tx, t, secret); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(f, "", "  ")
}

// read takes the sections of this version, and which secrets they have. A section that
// an update has dropped stays here: nobody says any more who may see it.
func (f *file) read(ctx context.Context, q sqlitestore.Queryer, sections []Definition) error {
	for _, d := range sections {
		body, had, err := d.give(ctx, q)
		if err != nil {
			return err
		}
		if name := d.about().name; body != nil {
			f.Sections[name] = body
		}
		if len(had) > 0 {
			f.Secrets[d.about().name] = had
		}
	}
	return nil
}

// stand reads where the tables of the app stand.
func (f *file) stand(ctx context.Context, q sqlitestore.Queryer) error {
	f.Steps = map[string]string{}
	return sqlitestore.Each(ctx, q, func(r *sql.Rows) error {
		var part, sums string
		var step int
		err := r.Scan(&part, &step, &sums, &f.Version)
		h := sha256.Sum256([]byte(sums))
		f.Steps[part] = fmt.Sprintf("%d %x", step, h[:8])
		return err
	}, "select name, step, sums, version from sqlitestore_parts")
}

func text1(r *sql.Rows) (s string, err error) {
	err = r.Scan(&s)
	return s, err
}

// inBytes is how a value of bytes stands in the file.
const inBytes = "base64:"

func tableRows(ctx context.Context, q sqlitestore.Queryer, table string, without []string) ([]map[string]any, error) {
	return sqlitestore.All(ctx, q, func(r *sql.Rows) (map[string]any, error) {
		names, err := r.Columns()
		if err != nil {
			return nil, err
		}
		vals, at := make([]any, len(names)), make([]any, len(names))
		for i := range vals {
			at[i] = &vals[i]
		}
		if err := r.Scan(at...); err != nil {
			return nil, err
		}
		row := map[string]any{}
		for i, n := range names {
			if slices.Contains(without, n) {
				continue
			}
			row[n] = vals[i]
			if b, is := vals[i].([]byte); is {
				row[n] = map[string]string{inBytes: base64.StdEncoding.EncodeToString(b)}
			}
		}
		return row, nil
	}, `select * from "`+strings.ReplaceAll(table, `"`, `""`)+`"`)
}

// TakeRows puts the rows of a table from a file into the app's own table. Only the
// app knows which row keeps the secret it has today: such a row keeps today's
// binding as well, or the secret does not open. A number is an int64 or a float64.
type TakeRows func(ctx context.Context, tx *sqlitestore.Tx, rows []map[string]any) error

// Report is what an import did.
type Report struct {
	// Sections were taken. Kept stay as they were: those that belong to this
	// installation, for which the values of the file are offered, and those of
	// [Settings.Without], for which nothing is.
	Sections, Kept []string
	// Changed are, by section, the fields that are new, in the form of
	// [Stored.Changed]. What follows from a section hangs on it, as after a Set.
	Changed map[string][]string
	// Unknown counts, by section, the fields this version does not know. The empty
	// name has the sections and tables it does not know. No name comes from the
	// file.
	Unknown map[string]int
	// Again are the secrets that a person has to give again, "mail.password": those that
	// were given for something else, and those that only the other side had.
	Again []string
}

// Import takes an exported file into the app's save, all of it or nothing: the
// app's function returns the error. The file has to be of the same app and the
// same steps of all parts, else the error is [ErrOtherForm]. An
// [errcode.FieldErrors] has the name of the section before each path. Secrets of
// today stay where they were given for the same.
func (s *Settings) Import(ctx context.Context, tx *sqlitestore.Tx, who string, b []byte, take map[string]TakeRows) (Report, error) {
	rep := Report{Changed: map[string][]string{}, Unknown: map[string]int{}}
	sections, err := s.moving()
	if err != nil {
		return rep, err
	}
	var here file
	in, err := parse(b)
	if err != nil {
		return rep, err
	}
	if e := here.stand(ctx, tx); e != nil {
		return rep, e
	}
	if in.App != s.app || !maps.Equal(in.Steps, here.Steps) {
		return rep, fmt.Errorf("%w (%.40q)", ErrOtherForm, in.Version)
	}
	for _, name := range s.without {
		_, values := in.Sections[name]
		_, secrets := in.Secrets[name]
		if values || secrets {
			rep.Kept = append(rep.Kept, name)
			delete(in.Sections, name)
		}
	}
	for _, d := range sections {
		name := d.about().name
		body, there := in.Sections[name]
		if !there {
			continue
		}
		delete(in.Sections, name)
		if e := rep.section(ctx, tx, who, d, body, in.Secrets[name]); e != nil {
			return rep, e
		}
	}
	if n := len(in.Sections); n > 0 {
		rep.Unknown[""] = n
	}
	err = rep.tables(ctx, tx, in.Tables, take)
	return rep, err
}

func (rep *Report) tables(ctx context.Context, tx *sqlitestore.Tx, in map[string][]map[string]any, take map[string]TakeRows) error {
	for _, name := range slices.Sorted(maps.Keys(in)) {
		do := take[name]
		if do == nil {
			rep.Unknown[""]++
			continue
		}
		for _, r := range in[name] {
			if err := natural(r); err != nil {
				return err
			}
		}
		if err := do(ctx, tx, in[name]); err != nil {
			return err
		}
	}
	return nil
}

// largest is more than any settings need. The file is read inside the save, and
// others wait for that.
const largest = 16 << 20

func parse(b []byte) (f file, err error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if len(b) > largest || d.Decode(&f) != nil || f.Form != form {
		return f, fmt.Errorf("%w: it is no file of settings", ErrOtherForm)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return f, fmt.Errorf("%w: there is something behind its end", ErrOtherForm)
	}
	// The first version of encoding/json takes "Sections" for "sections", and the last one
	// of two fields with one name.
	var exact map[string]jsontext.Value
	if err := jsonv2.Unmarshal(b, &exact); err != nil {
		return f, fmt.Errorf("%w: it is no file of settings, or has a field twice", ErrOtherForm)
	}
	known := fieldTypes(reflect.TypeFor[file]())
	for name := range exact {
		if known[name] == nil {
			return f, fmt.Errorf("%w: it has a field that is none of these: %s", ErrOtherForm, strings.Join(slices.Sorted(maps.Keys(known)), ", "))
		}
	}
	return f, nil
}

func (rep *Report) section(ctx context.Context, tx *sqlitestore.Tx, who string, d Definition, body []byte, had []string) error {
	a := d.about()
	if a.local {
		today, err := d.stored(ctx, tx)
		if err != nil {
			return err
		}
		again, err := d.offer(ctx, tx, today, string(body), had)
		rep.Kept, rep.Again = append(rep.Kept, a.name), append(rep.Again, again...)
		return err
	}
	t, err := d.take(ctx, tx, who, body, had)
	if err != nil {
		return err
	}
	rep.Sections, rep.Again = append(rep.Sections, a.name), append(rep.Again, t.again...)
	if len(t.changed) > 0 {
		rep.Changed[a.name] = t.changed
	}
	if t.unknown > 0 {
		rep.Unknown[a.name] = t.unknown
	}
	return nil
}

// natural gives a row the types the app's SQL takes.
func natural(row map[string]any) error {
	for name, v := range row {
		switch v := v.(type) {
		case json.Number:
			if n, err := v.Int64(); err == nil {
				row[name] = n
			} else if f, err := v.Float64(); err == nil && strings.ContainsAny(v.String(), ".eE") {
				row[name] = f
			} else {
				return fmt.Errorf("%w: a number is too large", ErrOtherForm)
			}
		case map[string]any:
			s, is := v[inBytes].(string)
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil || !is || len(v) != 1 {
				return fmt.Errorf("%w: a value has no known form", ErrOtherForm)
			}
			row[name] = b
		}
	}
	return nil
}
