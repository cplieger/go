package wiregen_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// TestGenerateNeedsDerive holds Generate to httpwire's Derive as the one
// check of a table's shape: a table Derive did not return is refused, so a
// table Derive refuses never generates.
func TestGenerateNeedsDerive(t *testing.T) {
	const want = "pass the table through httpwire.Derive"
	t.Run("a copy of a derived table", func(t *testing.T) {
		cp := *derivedTable(t)
		err := generateErr(t, tableRegistry(t, &cp))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Generate = %v, want %q", err, want)
		}
	})
	for _, c := range []struct {
		edit   func(*httpwire.Table)
		name   string
		refuse string
	}{
		{name: "a Keyed row on a scheme outside a cookie or header", refuse: `"jobs.start": a Keyed row's scheme "key" carries its credential in a cookie or header only`, edit: func(tbl *httpwire.Table) {
			for i := range tbl.Schemes {
				if tbl.Schemes[i].Name == table.SchemeKey {
					tbl.Schemes[i].Kind = httpwire.SchemeMutualTLS
				}
			}
		}},
		{name: "a scheme parameter naming a declared header", refuse: `Headers field "Fixture-As" is scheme "header_key"'s credential field`, edit: func(tbl *httpwire.Table) {
			withRowsNamed("notes.audit")(tbl)
			tbl.Schemes = append(tbl.Schemes, httpwire.Scheme{Name: "header_key", Kind: httpwire.SchemeAPIKeyHeader, Param: "Fixture-As"})
			tbl.Endpoints = append(tbl.Endpoints, jobRow("peers.keyed", "/peers/keyed", httpwire.Access{Class: httpwire.Key, Scope: "read", Schemes: []string{"header_key"}}))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tbl := table.Table()
			c.edit(tbl)
			if _, err := httpwire.Derive(tbl, table.GuardCodes); err == nil || !strings.Contains(err.Error(), c.refuse) {
				t.Errorf("Derive = %v, want %q", err, c.refuse)
			}
			err := generateErr(t, tableRegistry(t, tbl))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Generate = %v, want %q", err, want)
			}
		})
	}
}
