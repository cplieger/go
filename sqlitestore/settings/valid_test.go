package settings_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
)

type keeping struct {
	Days   int    `json:"days"`
	Colour string `json:"colour"`
}

// sevenOrMore stands in for what the type of a page's field says.
func sevenOrMore(v any) (bad errcode.FieldErrors, err error) {
	if k, is := v.(keeping); is && k.Days < 7 {
		bad = append(bad, errcode.Field{Path: "days", Code: errcode.FieldRange})
	}
	return bad, nil
}

// An update has moved a limit, changed a type, or a disk has left half a text. What an app
// deletes by the days that are stored then nobody has chosen.
func TestGet_onlyWhatIsValid(t *testing.T) {
	section := &settings.Section[keeping]{Name: "history", Default: func() keeping { return keeping{Days: 30, Colour: "red"} }}
	all, err := settings.New("notes", sealed.NewEphemeral(), sevenOrMore, section)
	if err != nil {
		t.Fatal(err)
	}
	if !all.Bounded() {
		t.Error("Bounded() = false with bounds")
	}
	db := appWith(t, all, sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: "create table x(n int) strict"}}})
	save := func(do func(ctx context.Context, tx *sqlitestore.Tx) error) {
		t.Helper()
		if err := db.Save(t.Context(), do); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name, stored   string
		days           int      // 0 is none
		colour         string   // empty is none
		unread, broken []string // the paths of Unread and of Invalid
	}{
		{"nobody has saved it", "", 30, "red", nil, nil},
		{"all is valid", `{"days":14,"colour":"blue"}`, 14, "blue", nil, nil},
		{"below the least", `{"days":0,"colour":"blue"}`, 0, "blue", nil, []string{"days"}},
		{"a text for a number", `{"days":"14","colour":"blue"}`, 0, "blue", []string{"days"}, []string{"days"}},
		{"half a text", `{"days":14,"col`, 0, "", []string{"body"}, []string{"body"}},
		{"no object", `[14]`, 0, "", []string{"body"}, []string{"body"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			save(func(ctx context.Context, tx *sqlitestore.Tx) error {
				_, err := tx.ExecContext(ctx, "delete from settings_sections")
				if err == nil && tt.stored != "" {
					_, err = tx.ExecContext(ctx, "insert into settings_sections values('history', ?, 'T', '', '', '', 1, null)", tt.stored)
				}
				return err
			})
			if err := db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
				for on, want := range map[string]bool{"days": tt.days > 0, "colour": tt.colour != "", "": tt.broken == nil} {
					names := slices.DeleteFunc([]string{on}, func(s string) bool { return s == "" })
					got, err := section.Get(ctx, tx, names...)
					if (err == nil) != want || !want && !errors.Is(err, settings.ErrInvalid) {
						t.Errorf("Get(%q) = %+v, %v, want a value: %t", on, got, err, want)
					}
					if err != nil && got != (keeping{}) {
						t.Errorf("Get(%q) has %+v beside its error", on, got)
					}
					if err == nil && (on != "colour" && got.Days != tt.days || on != "days" && got.Colour != tt.colour) {
						t.Errorf("Get(%q) = %+v, want %d and %q", on, got, tt.days, tt.colour)
					}
				}
				st, err := section.Stored(ctx, tx)
				if err != nil {
					return err
				}
				var paths []string
				for _, f := range st.Invalid {
					paths = append(paths, f.Path)
				}
				if !slices.Equal(st.Unread, tt.unread) || !slices.Equal(paths, tt.broken) {
					t.Errorf("Stored() has nobody read %v and not valid %v, want %v and %v", st.Unread, paths, tt.unread, tt.broken)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			conditions := func() (n int, since time.Time) {
				t.Helper()
				if err := db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
					told, err := all.Conditions(ctx, tx)
					for _, c := range told {
						if e := settings.ConditionCodes().Check(c); e != nil || c.ID != "history" {
							t.Errorf("%+v: %v", c, e)
						}
						since = c.Since
					}
					n = len(told)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return n, since
			}
			n, since := conditions()
			if (n == 1) != (tt.broken != nil) {
				t.Errorf("%d conditions, want one: %t", n, tt.broken != nil)
			}
			if _, again := conditions(); !again.Equal(since) {
				t.Errorf("since %v and a moment later since %v", since, again)
			}

			// A switch changes one field, and never saves a default for another one unseen.
			whole := slices.Equal(tt.broken, []string{"body"})
			if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
				_, err := section.Change(ctx, tx, "ada", func(k *keeping) error { k.Colour = "green"; return nil })
				return err
			}); errors.Is(err, settings.ErrInvalid) != whole || err != nil && !whole {
				t.Errorf("Change() error = %v, want %v: %t", err, settings.ErrInvalid, whole)
			}

			// A person repairs it on the page, whatever it was.
			save(func(ctx context.Context, tx *sqlitestore.Tx) error {
				st, err := section.Stored(ctx, tx)
				if err == nil {
					_, err = section.Set(ctx, tx, "ada", settings.Input[keeping]{Tag: st.Tag, Value: keeping{Days: 21, Colour: "green"}})
				}
				return err
			})
			if n, _ := conditions(); n != 0 {
				t.Errorf("%d conditions after a person has saved it, want none", n)
			}
		})
	}
}

// What was there before keeps nobody from saving another field, and nobody can choose it.
func TestSet_besideAValueOutOfBounds(t *testing.T) {
	section := &settings.Section[keeping]{Name: "history", Default: func() keeping { return keeping{Days: 30} }}
	all, err := settings.New("notes", sealed.NewEphemeral(), sevenOrMore, section)
	if err != nil {
		t.Fatal(err)
	}
	db := appWith(t, all, sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: "create table x(n int) strict"}}})
	set := func(days int, colour string) error {
		return db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			st, err := section.Stored(ctx, tx)
			if err == nil {
				_, err = section.Set(ctx, tx, "ada", settings.Input[keeping]{Tag: st.Tag, Value: keeping{days, colour}})
			}
			return err
		})
	}
	if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, `insert into settings_sections values('history', '{"days":3,"colour":""}', 'T', '', '', '', 1, null)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := set(3, "blue"); err != nil {
		t.Errorf("Set() of the colour alone error = %v", err)
	}
	var bad errcode.FieldErrors
	if err := set(2, "blue"); !errors.As(err, &bad) || len(bad) != 1 || bad[0].Path != "days" {
		t.Errorf("Set() of two days error = %v, want that it refuses the days", err)
	}
}

func TestGet_namesThatAreNone(t *testing.T) {
	section := &settings.Section[keeping]{Name: "history"}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, section)
	if err != nil {
		t.Fatal(err)
	}
	if all.Bounded() {
		t.Error("Bounded() = true without bounds")
	}
	db := appWith(t, all, sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: "create table x(n int) strict"}}})
	if err := db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := section.Get(ctx, tx, "dayz")
		return err
	}); !errors.Is(err, settings.ErrConfig) || !strings.Contains(err.Error(), "dayz") {
		t.Errorf("Get() of a field that is not there error = %v, want %v", err, settings.ErrConfig)
	}
	if _, err := settings.New("notes", sealed.NewEphemeral(), sevenOrMore, &settings.Section[keeping]{Name: "history"}); err == nil {
		t.Error("New() takes a default out of the bounds")
	}
}

// A file of settings never has the default in the place of what nobody can read, and the
// machine that takes it keeps its own there.
func TestExport_whatNobodyCanRead(t *testing.T) {
	section := &settings.Section[keeping]{Name: "history", Default: func() keeping { return keeping{Days: 7, Colour: "red"} }}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, section)
	if err != nil {
		t.Fatal(err)
	}
	db := appWith(t, all, sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: "create table x(n int) strict"}}})
	if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, `insert into settings_sections values('history', '{"days', 'T', '', '', '', 1, null)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	store := func(body string) {
		t.Helper()
		if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "update settings_sections set body = ?", body)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for broken, want := range map[string]keeping{`{"days`: {30, "green"}, `{"days":"14","colour":"blue"}`: {30, "blue"}} {
		store(broken)
		text, err := all.Export(t.Context(), db, nil)
		if err != nil || strings.Contains(string(text), "days") {
			t.Errorf("Export() of %s = %s, %v, want no days in it", broken, text, err)
		}
		store(`{"days":30,"colour":"green"}`)
		if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			if _, err := all.Import(ctx, tx, "ada", text, nil); err != nil {
				return err
			}
			got, err := section.Get(ctx, tx)
			if got != want {
				t.Errorf("after the import of %s the section is %+v, want %+v", broken, got, want)
			}
			return err
		}); err != nil {
			t.Errorf("Import() of %s: %v", broken, err)
		}
	}
	if err := settings.ConditionCodes().Validate(); err != nil {
		t.Error(err)
	}
}

// A field can have the name that stands for all of a section.
func TestGet_aFieldNamedBody(t *testing.T) {
	type letter struct {
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	section := &settings.Section[letter]{Name: "letter"}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, section)
	if err != nil {
		t.Fatal(err)
	}
	db := appWith(t, all, sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: "create table x(n int) strict"}}})
	if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		if _, err := tx.ExecContext(ctx, `insert into settings_sections values('letter', '{"subject":"hello","body":7}', 'T', '', '', '', 1, null)`); err != nil {
			return err
		}
		if got, err := section.Get(ctx, tx, "subject"); err != nil || got.Subject != "hello" {
			t.Errorf("Get() of the subject = %+v, %v", got, err)
		}
		if _, err := section.Get(ctx, tx, "body"); !errors.Is(err, settings.ErrInvalid) {
			t.Errorf("Get() of the body error = %v, want %v", err, settings.ErrInvalid)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
