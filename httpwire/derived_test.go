package httpwire_test

import (
	"testing"

	"github.com/cplieger/go/httpwire"
)

func TestOnlyDerivesOutputIsDerived(t *testing.T) {
	derived := func(t *testing.T, tb *httpwire.Table) *httpwire.Table {
		t.Helper()
		d, err := httpwire.Derive(described(tb), guardCodes)
		if err != nil {
			t.Fatalf("Derive: %v", err)
		}
		return d
	}
	cases := []struct {
		table func(t *testing.T) *httpwire.Table
		name  string
		want  bool
	}{
		{name: "a table built by hand", table: fixtureTable},
		{name: "a nil table", table: func(*testing.T) *httpwire.Table { return nil }},
		{name: "Derive's output", want: true, table: func(t *testing.T) *httpwire.Table {
			return derived(t, fixtureTable(t))
		}},
		{name: "Derive's input after Derive", table: func(t *testing.T) *httpwire.Table {
			tb := fixtureTable(t)
			derived(t, tb)
			return tb
		}},
		{name: "a copy of Derive's output", table: func(t *testing.T) *httpwire.Table {
			c := *derived(t, fixtureTable(t))
			return &c
		}},
		{name: "Derive's output over a derived table", want: true, table: func(t *testing.T) *httpwire.Table {
			return derived(t, derived(t, fixtureTable(t)))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.table(t).Derived(); got != tc.want {
				t.Errorf("Derived() = %v, want %v", got, tc.want)
			}
		})
	}
}
