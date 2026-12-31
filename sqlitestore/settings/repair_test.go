package settings_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
)

// Somebody has shut themselves out by a setting, and nobody can read the section any more. The
// command on the server is their only way back.
func TestRepair(t *testing.T) {
	type reach struct {
		Proxies []string `json:"proxies"`
		Port    int      `json:"port"`
	}
	section := &settings.Section[reach]{Name: "reach", Default: func() reach { return reach{Port: 443} }}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, section)
	if err != nil {
		t.Fatal(err)
	}
	db := appWith(t, all, sqlitestore.Part{Name: "app"})
	trust := func(r *reach) error { r.Proxies = []string{"10.0.0.2"}; return nil }
	for body, port := range map[string]int{`{"port":8443}`: 8443, `{"port":"x"}`: 443, `[]`: 443, `null`: 443, `{`: 443, "": 443} {
		if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			if _, err := tx.ExecContext(ctx, "delete from settings_sections"); err != nil {
				return err
			}
			if body != "" {
				if _, err := tx.ExecContext(ctx, "insert into settings_sections(name, body, tag, was, mark, who, at) values('reach', ?, 'abc', '', '', '', 1)", body); err != nil {
					return err
				}
			}
			whole := body == "[]" || body == "null" || body == "{"
			if _, err := section.Get(ctx, tx, "proxies"); errors.Is(err, settings.ErrInvalid) != whole {
				t.Errorf("%s: Get() error = %v, want %v: %t", body, err, settings.ErrInvalid, whole)
			}
			st, err := section.Repair(ctx, tx, "server", trust)
			if err != nil {
				t.Errorf("%s: Repair() error = %v", body, err)
			}
			if slices.Contains(st.Changed, "body") != whole || !slices.Contains(st.Changed, "proxies") {
				t.Errorf("%s: Repair() has changed %v, want the proxies, and the body: %t", body, st.Changed, whole)
			}
			got, err := section.Get(ctx, tx, "proxies")
			if err != nil || len(got.Proxies) != 1 || got.Port != port {
				t.Errorf("%s: after the repair %+v, %v, want the proxy and the port %d", body, got, err, port)
			}
			own := errors.New("no")
			if _, err := section.Repair(ctx, tx, "server", func(*reach) error { return own }); !errors.Is(err, own) {
				t.Errorf("%s: Repair() error = %v, want that of the function", body, err)
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
	}
}

// Somebody takes the defaults over what nobody could read. The page then says that it was them,
// and not whoever saved last week. A save with nothing new in it leaves the name.
func TestSet_overWhatNobodyCouldRead(t *testing.T) {
	type reach struct {
		Port int `json:"port"`
	}
	section := &settings.Section[reach]{Name: "reach", Default: func() reach { return reach{Port: 443} }}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, section)
	if err != nil {
		t.Fatal(err)
	}
	db := appWith(t, all, sqlitestore.Part{Name: "app"})
	for body, who := range map[string]string{`[]`: "ada", `null`: "ada", `{"port":"x"}`: "ada", `{"port":443}`: "anna"} {
		if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "insert or replace into settings_sections(name, body, tag, was, mark, who, at) values('reach', ?, 'abc', '', '', 'anna', 1)", body)
			if err != nil {
				return err
			}
			st, err := section.Set(ctx, tx, "ada", settings.Input[reach]{Tag: "abc", Value: reach{Port: 443}})
			if err != nil || st.Who != who {
				t.Errorf("%s: Set() is by %q, %v, want %q", body, st.Who, err, who)
			}
			return err
		}); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
	}
}

// The command sets a field that nobody can read to its default. Nothing differs then from what is
// read, so it has to say which one it means. The other one stays as it is stored.
func TestRepair_aFieldToItsDefault(t *testing.T) {
	type reach struct {
		Address string `json:"address"`
		Port    int    `json:"port"`
	}
	section := &settings.Section[reach]{Name: "reach", Default: func() reach { return reach{Port: 443} }}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, section)
	if err != nil {
		t.Fatal(err)
	}
	if err := appWith(t, all, sqlitestore.Part{Name: "app"}).Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		if _, err := tx.ExecContext(ctx, `insert into settings_sections(name, body, tag, was, mark, who, at) values('reach', '{"address":7,"port":"x"}', 'abc', '', '', 'anna', 1)`); err != nil {
			return err
		}
		if _, err := section.Repair(ctx, tx, "server", func(r *reach) error { r.Address = ""; return nil }, "address"); err != nil {
			return err
		}
		st, err := section.Stored(ctx, tx)
		if !slices.Equal(st.Unread, []string{"port"}) || st.Who != "server" {
			t.Errorf("after the repair of the address nobody can read %v, by %q, want the port alone, by the server", st.Unread, st.Who)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
