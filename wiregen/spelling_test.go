package wiregen_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/spelling"
)

// TestATablesNamesAreSnakeCase: Generate names every parameter and JSON
// member of a table that is not snake_case in one error, each at its field
// with the right spelling, where the name holds one: in Params, Query, a
// request at any depth, a union's tag and case, and an answer. A map's keys
// and the names that keep the rule are no part of it.
func TestATablesNamesAreSnakeCase(t *testing.T) {
	r := withRows(t, newTestRegistry(), httpwire.Endpoint{
		Name: "items.save", Method: "PUT", Path: "/api/items/{itemID}", IfMatch: true,
		Params: typ[spelling.Params](), Query: typ[spelling.Query](), Request: typ[spelling.Body](), Response: typ[spelling.Names](),
	})
	r.Unions = []wiregen.Union{{Type: wiregen.TypeRef[spelling.Command](), Tag: "cmdType", Cases: map[string][]string{"rename": {"newName"}}}}
	const pkg = "github.com/cplieger/go/wiregen/v3/testdata/spelling."
	var want []string
	for _, c := range []struct{ field, name, right string }{
		{"Params.Item", "itemID", "item_id"},
		{"Query.PerPage", "perPage", "per_page"},
		{"Body.Paged.NextPage", "nextPage", "next_page"},
		{"Part.Kind", "part-kind", "part_kind"},
		{"Command.Type", "cmdType", "cmd_type"},
		{"Command.NewName", "newName", "new_name"},
		{"Names.Camel", "userID", "user_id"},
		{"Names.Pascal", "DisplayName", "display_name"},
		{"Names.Short", "HTTPPort", "http_port"},
		{"Names.Plural", "userIDs", "user_ids"},
		{"Names.PluralMid", "userIDsList", "user_ids_list"},
		{"Names.ServerName", "HTTPServer", "http_server"},
		{"Names.Digit", "sha256Sum", "sha256_sum"},
		{"Names.Hyphen", "sort-by", "sort_by"},
		{"Names.Dot", "a.b", "a_b"},
		{"Names.Double", "a__b", "a_b"},
		{"Names.Leading", "_a", "a"},
		{"Names.Trailing", "b_", "b"},
		{"Names.DigitFirst", "2fa", ""},
		{"Names.Accent", "größe", ""},
		{"Names.Untagged", "Untagged", "untagged"},
		{"PasskeyResponse.ClientData", "clientDataJSON", "client_data_json"},
		{"SignIn.KeepMe", "keepMe", "keep_me"},
	} {
		why := pkg + c.field + `: has the wire name "` + c.name + `", which is not snake_case`
		if c.right != "" {
			why += "; write " + c.right
		}
		want = append(want, why)
	}
	slices.Sort(want)
	_, err := r.openapiFile(t.Context())
	if got := ruleReasons(t, err); !slices.Equal(got, want) {
		t.Errorf("reasons:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// A union answers for the names of its cases, also where a test value is drawn
// from a case.
func TestAUnionsForeignNamesHoldForItsCases(t *testing.T) {
	r := withRows(t, newTestRegistry(), httpwire.Endpoint{Name: "items.made", Method: "POST", Path: "/api/items/made", Request: typ[spelling.Answer]()})
	r.Unions = []wiregen.Union{{Type: wiregen.TypeRef[spelling.Answer](), Tag: "kind", Cases: map[string][]string{"made": {"rawId"}}}}
	if got := mustGen(t, r.arbitrariesFile); !strings.Contains(got, "rawId") {
		t.Errorf("the test values have no rawId:\n%s", got)
	}
}
