package settings

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
)

// Secret is a secret of a section.
type Secret struct {
	// Name is the secret's for good, "password".
	Name string
	// For names the fields it was given for, "host", "port" and "user", or is
	// [Always]. After a restore or an import today's secret stays only where all
	// of them say the same: else it would be sent to another address.
	For []string
}

// Always is for a secret that no field of its section belongs to, such as the key
// to a service with one fixed address.
var Always = []string{"*"}

// fits looks at a secret when the app starts. fields is nil where they are only
// known while the app runs.
func (x Secret) fits(fields []string) error {
	switch {
	case !goodName(x.Name):
		return fmt.Errorf("%q is no name for a secret: lower case letters, digits and _", x.Name)
	case len(x.For) == 0:
		return fmt.Errorf("the secret %q is for nothing: name its fields, or Always", x.Name)
	case fields == nil || slices.Equal(x.For, Always):
		return nil
	}
	for _, f := range x.For {
		if !slices.Contains(fields, f) {
			return fmt.Errorf("the secret %q is for %q, which is no field", x.Name, f)
		}
	}
	return nil
}

// SecretState is how a secret is.
type SecretState string

// The states of a secret.
const (
	// NotSet: there is none.
	NotSet SecretState = "not_set"
	// Usable: it is there and opens.
	Usable SecretState = "usable"
	// Again: there was one and a person has to type it again, after a restore or
	// because the key that sealed it is lost.
	Again SecretState = "again"
)

// SecretChange is what a save does with a secret, [Replace] or [Clear].
type SecretChange struct {
	text  masked.Secret
	clear bool
}

// Replace puts text in the place of the secret. An empty text changes nothing,
// as an empty field of a page does.
func Replace(text masked.Secret) SecretChange { return SecretChange{text: text} }

// Clear removes the secret.
func Clear() SecretChange { return SecretChange{clear: true} }

// ErrDoesNotOpen says that a sealed text is missing, was sealed with a key that is
// lost, or belongs to another row. A person has to give the secret again. It is
// no fault of the store.
var ErrDoesNotOpen = errors.New("settings: the secret does not open, it has to be given again")

// Seal seals a secret for a table of the app's own. The text opens only for the
// same table, row and binding, so one that was moved does not open. binding is a
// number of the row that is new with each secret.
func Seal(s *sealed.Sealer, table, row string, binding int64, text masked.Secret) (string, error) {
	return s.SealAtRest(purpose(table, row, binding), []byte(text.Reveal()))
}

// OpenSealed opens what Seal has sealed. Its error is [ErrDoesNotOpen].
func OpenSealed(s *sealed.Sealer, table, row string, binding int64, text string) (masked.Secret, error) {
	b, _, err := s.OpenAtRest(purpose(table, row, binding), text)
	if err != nil {
		return masked.Secret{}, fmt.Errorf("%w: %w", ErrDoesNotOpen, err)
	}
	return masked.NewSecret(string(b)), nil
}

// Sealed counts the sealed secrets that are stored: those of all sections, and the values in
// columns, "connections.token", which have what [Seal] gave. It opens nothing, so it needs no
// key. An app whose key file is missing makes a new one only when this is 0 for each file of
// its store: with an error nobody knows, and with a new key no secret opens any more.
func Sealed(ctx context.Context, q sqlitestore.Queryer, columns ...string) (all int, err error) {
	for _, column := range append([]string{secretsTable + ".text"}, columns...) {
		table, name, named := strings.Cut(column, ".")
		if !named {
			return 0, fmt.Errorf("%w: a secret is named table.column, not %q", ErrConfig, column)
		}
		n, _, e := sqlitestore.One(ctx, q, func(r *sql.Rows) (n int, err error) { err = r.Scan(&n); return n, err },
			"select count(nullif("+quoted(name)+", '')) from main."+quoted(table))
		if e != nil {
			return 0, e
		}
		all += n
	}
	return all, nil
}

func purpose(table, row string, binding int64) sealed.Purpose {
	return sealed.Purpose(fmt.Sprintf("sqlitestore:%d:%s:%d:%s:%d", len(table), table, len(row), row, binding))
}

// secretsTable is what the secrets of the sections are sealed for, with their
// binding. A section or a secret can so get another name in a step of the app.
const secretsTable = "settings_secrets"

// secretRow is a secret to put, with no text to remove it.
type secretRow struct {
	name    string
	binding int64
	text    sql.NullString
	at      int64
	gone    bool
}

func (c secretRow) put(ctx context.Context, tx *sqlitestore.Tx, section string) error {
	if c.gone {
		_, err := tx.ExecContext(ctx, "delete from settings_secrets where section = ? and name = ?", section, c.name)
		return err
	}
	_, err := tx.ExecContext(ctx, "insert into settings_secrets values(?1, ?2, ?3, ?4, ?5) on conflict do update set binding=?3, text=?4, at=?5", section, c.name, c.binding, c.text, c.at)
	return err
}

func storedSecret(ctx context.Context, q sqlitestore.Queryer, section, name string) (secretRow, bool, error) {
	return sqlitestore.One(ctx, q, func(r *sql.Rows) (c secretRow, err error) {
		c.name = name
		err = r.Scan(&c.binding, &c.text, &c.at)
		return c, err
	}, "select binding, text, at from settings_secrets where section = ? and name = ?", section, name)
}

// Secret returns a secret for the app's own use. Without [Usable] it is empty.
func (s *Section[T]) Secret(ctx context.Context, q sqlitestore.Queryer, name string) (masked.Secret, SecretState, error) {
	if !slices.ContainsFunc(s.Secrets, func(x Secret) bool { return x.Name == name }) {
		return masked.Secret{}, NotSet, fmt.Errorf("settings: section %q has no secret %q", s.Name, name)
	}
	c, there, err := storedSecret(ctx, q, s.Name, name)
	if err != nil || !there {
		return masked.Secret{}, NotSet, err
	}
	text, err := OpenSealed(s.seal, secretsTable, "", c.binding, c.text.String)
	if err != nil {
		return masked.Secret{}, Again, nil //nolint:nilerr // the state says it
	}
	return text, Usable, nil
}

func (s *Section[T]) states(ctx context.Context, q sqlitestore.Queryer) (map[string]SecretState, error) {
	all := make(map[string]SecretState, len(s.Secrets))
	for _, x := range s.Secrets {
		_, state, err := s.Secret(ctx, q, x.Name)
		if err != nil {
			return nil, err
		}
		all[x.Name] = state
	}
	return all, nil
}

// changes are the rows to put. A secret that is typed counts as a new one, also when it
// is the same: else whoever may save could find out whether a guess is right.
func (s *Section[T]) changes(ctx context.Context, q sqlitestore.Queryer, in map[string]SecretChange) (todo []secretRow, bad errcode.FieldErrors, err error) {
	for _, name := range slices.Sorted(maps.Keys(in)) {
		if !slices.ContainsFunc(s.Secrets, func(x Secret) bool { return x.Name == name }) {
			return nil, errcode.FieldErrors{{Path: "secrets", Code: errcode.FieldUnknown}}, nil
		}
		c := in[name]
		_, state, err := s.Secret(ctx, q, name)
		if err != nil {
			return nil, nil, err
		}
		switch {
		case c.clear && state != NotSet:
			todo = append(todo, secretRow{name: name, gone: true})
		case c.clear, c.text.IsZero(), c.text.Reveal() == "":
		default:
			r := secretRow{name: name, binding: newBinding(), at: now()}
			r.text.String, err = Seal(s.seal, secretsTable, "", r.binding, c.text)
			if errors.Is(err, sealed.ErrTooLarge) {
				bad = append(bad, errcode.Field{Path: "secrets." + name, Code: errcode.FieldRange})
				continue
			}
			if err != nil {
				return nil, nil, err
			}
			r.text.Valid = true
			todo = append(todo, r)
		}
	}
	return todo, bad, nil
}

// Try returns a section as a save would leave it, with its secrets for the app's own
// use, and saves nothing: for a button such as "test the connection". It looks at no
// tag, and refuses the fields that [Section.Set] would refuse. A stored secret is taken
// also for another address, as by a save. One that a person has to type again is missing
// there, as one that nobody has given.
func (s *Section[T]) Try(ctx context.Context, q sqlitestore.Queryer, in Input[T]) (v T, secrets map[string]masked.Secret, err error) {
	r, err := s.stored(ctx, q)
	if err != nil {
		return v, nil, err
	}
	old, err := s.read(ctx, q, r)
	if err != nil {
		return v, nil, err
	}
	diff, err := s.differences(old.Value, in.Value)
	if err != nil {
		return v, nil, err
	}
	_, bad, err := s.changes(ctx, q, in.Secrets)
	if err != nil {
		return v, nil, err
	}
	bad = append(s.refused(in.Value, old, append(slices.Clone(diff), old.Unread...)), bad...)
	secrets = map[string]masked.Secret{}
	for _, x := range s.Secrets {
		text, state, err := s.after(ctx, q, x.Name, in.Secrets[x.Name])
		if err != nil {
			return v, nil, err
		}
		if state == Usable {
			secrets[x.Name] = text
		}
	}
	if len(bad) > 0 {
		return v, nil, bad
	}
	return in.Value, secrets, nil
}

// after is a secret as it is after a change.
func (s *Section[T]) after(ctx context.Context, q sqlitestore.Queryer, name string, c SecretChange) (masked.Secret, SecretState, error) {
	switch {
	case c.clear:
		return masked.Secret{}, NotSet, nil
	case c.text.IsZero(), c.text.Reveal() == "":
		return s.Secret(ctx, q, name)
	}
	return c.text, Usable, nil
}

// newBinding is a number that fits a column of SQLite, and is never 0.
func newBinding() int64 {
	var b [8]byte
	rand.Read(b[:])
	return int64(binary.BigEndian.Uint64(b[:])>>1) | 1 //nolint:gosec // 63 bits
}

// takeSecret brings today's secret into a file that takes today's place, where it
// was given for the same as there. Otherwise, and where today has none, that file
// keeps what it has: a backup has only that there was one. With all, what today does
// not have goes.
func takeSecret(ctx context.Context, today, tx *sqlitestore.Tx, section, name string, same, all bool) error {
	if !same {
		return nil
	}
	c, there, err := storedSecret(ctx, today, section, name)
	if err != nil || !there && !all {
		return err
	}
	c.name, c.gone = name, !there
	return c.put(ctx, tx, section)
}
