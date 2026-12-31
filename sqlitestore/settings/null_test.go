package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
)

// maybe is a T or null, as httpwire.Null is.
type maybe[T any] struct {
	V     T
	Valid bool
}

func (maybe[T]) NullOf() reflect.Type { return reflect.TypeFor[T]() }

func (m maybe[T]) MarshalJSON() ([]byte, error) {
	if !m.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(m.V)
}

func (m *maybe[T]) UnmarshalJSON(b []byte) error {
	*m = maybe[T]{Valid: string(b) != "null"}
	if !m.Valid {
		return nil
	}
	return json.Unmarshal(b, &m.V)
}

type rest struct {
	Days    int  `json:"days"`
	Enabled bool `json:"enabled"`
}

type agent struct {
	Limit maybe[int]            `json:"limit"`
	Rest  maybe[rest]           `json:"rest"`
	Hosts maybe[map[string]int] `json:"hosts"`
}

func just[T any](v T) maybe[T] { return maybe[T]{v, true} }

// "For ever" is a null that somebody has chosen. Taken for a missing value it would read as the
// default, and a job would delete by it.
func TestSection_aNullThatIsAValue(t *testing.T) {
	bounds := func(v any) (bad errcode.FieldErrors, err error) {
		if a, is := v.(agent); is && a.Rest.V.Days > 1000 {
			bad = append(bad, errcode.Field{Path: "rest.days", Code: errcode.FieldMalformed})
		}
		return bad, nil
	}
	section := &settings.Section[agent]{Name: "agent", Default: func() agent {
		return agent{Limit: just(30), Rest: just(rest{Days: 7, Enabled: true})}
	}}
	all, err := settings.New("notes", sealed.NewEphemeral(), bounds, section)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	db := appWith(t, all, sqlitestore.Part{Name: "app"})
	save := func(v agent) (st settings.Stored[agent]) {
		t.Helper()
		if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			was, err := section.Stored(ctx, tx)
			if err == nil {
				st, err = section.Set(ctx, tx, alice, settings.Input[agent]{Tag: was.Tag, Value: v})
			}
			return err
		}); err != nil {
			t.Fatalf("Set(%+v) error = %v", v, err)
		}
		return st
	}
	if _, err := settings.New("notes", nil, nil, &settings.Section[maybe[rest]]{Name: "rest"}); !errors.Is(err, settings.ErrConfig) {
		t.Errorf("New() with a section that can be null itself error = %v, want %v", err, settings.ErrConfig)
	}
	save(agent{Limit: just(31)})
	for body, want := range map[string]agent{
		`{"limit":null,"rest":null}`:         {},
		`{"limit":400,"rest":{"days":400}}`:  {Limit: just(400), Rest: just(rest{Days: 400, Enabled: true})},
		`{"rest":{"days":"many"}}`:           {Limit: just(30), Rest: just(rest{Days: 7, Enabled: true})},
		`{"limit":1,"rest":{"days":100000}}`: {Limit: just(1), Rest: just(rest{Days: 100000, Enabled: true})},
	} {
		if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			if _, err := tx.ExecContext(ctx, "update settings_sections set body = ?", body); err != nil {
				return err
			}
			st, err := section.Stored(ctx, tx)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(st.Value, want) {
				t.Errorf("%s reads as %+v, want %+v", body, st.Value, want)
			}
			if _, err := section.Get(ctx, tx, "limit"); err != nil {
				t.Errorf("%s: Get() of the limit error = %v", body, err)
			}
			_, err = section.Get(ctx, tx, "rest.days")
			if wrong := want.Rest.V.Days > 1000 || st.Unread != nil; (err != nil) != wrong {
				t.Errorf("%s: Get() of the days error = %v, want one: %t", body, err, wrong)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	save(agent{Limit: just(1), Rest: just(rest{Days: 1})})
	if st := save(agent{}); !slices.Equal(st.Changed, []string{"limit", "rest"}) || !reflect.DeepEqual(st.Value, agent{}) {
		t.Errorf("a save of null has changed %v to %+v, want the limit and the rest", st.Changed, st.Value)
	}
	file, err := all.Export(t.Context(), db, nil)
	if err != nil {
		t.Fatal(err)
	}
	save(agent{Limit: just(30)})
	if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		rep, err := all.Import(ctx, tx, alice, file, nil)
		if err != nil {
			return err
		}
		if got, err := section.Get(ctx, tx); err != nil || got.Limit.Valid || !slices.Equal(rep.Changed["agent"], []string{"limit"}) {
			t.Errorf("a file with null over 30 gives %+v, %v and names %v, want null and the limit", got.Limit, err, rep.Changed)
		}
		return nil
	}); err != nil {
		t.Fatalf("Import() error = %v", err)
	}
	none := agent{Hosts: just(map[string]int{})}
	if st := save(none); !slices.Equal(st.Changed, []string{"hosts"}) || !reflect.DeepEqual(st.Value, none) {
		t.Errorf("a save of an empty map in the place of null has changed %v to %+v, want the hosts", st.Changed, st.Value)
	}
}
