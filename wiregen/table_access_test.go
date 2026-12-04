package wiregen_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/hosttable"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// The expected values here come from the fixture rows, httpwire's row
// fields and parsers, and the document shapes the table's readers agree on.

func rowNamed(t *testing.T, d *httpwire.Table, name string) *httpwire.Endpoint {
	t.Helper()
	rows := tableRows(d)
	i := slices.IndexFunc(rows, func(e httpwire.Endpoint) bool { return e.Name == name })
	if i < 0 {
		t.Fatalf("the table has no row %s", name)
	}
	return &rows[i]
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// headerParam is op's header parameter named name, compared
// case-insensitively (RFC 9110 section 5.1), or nil.
func headerParam(op map[string]any, name string) map[string]any {
	params, _ := op["parameters"].([]any)
	for _, p := range params {
		if n, _ := obj(p)["name"].(string); obj(p)["in"] == "header" && strings.EqualFold(n, name) {
			return obj(p)
		}
	}
	return nil
}

// noFormatterRows clears every Keyed and IfMatch row, the rows whose client
// imports @cplieger/httpwire's formatters, with the fields Derive takes only
// on a Keyed row.
func noFormatterRows(tbl *httpwire.Table) {
	for i := range tbl.Endpoints {
		ep := &tbl.Endpoints[i]
		ep.Keyed, ep.IfMatch = false, false
		ep.Window, ep.Result = 0, ""
	}
}

// jobRow is a GET row of a Job admitted by a, through the fixture's schemes
// its class accepts when a names none.
func jobRow(name, path string, a httpwire.Access) httpwire.Endpoint {
	if a.Schemes == nil {
		a.Schemes = classSchemes[a.Class]
	}
	return httpwire.Endpoint{
		Name: name, Method: http.MethodGet, Path: path, Summary: "S", Description: "D.",
		Response: reflect.TypeFor[table.Job](), Access: a,
	}
}

// classSchemes is the fixture's schemes each class admits by.
var classSchemes = map[httpwire.Class][]string{
	httpwire.Session: {table.SchemeSession},
	httpwire.Key:     {table.SchemeKey},
	httpwire.Scoped:  {table.SchemeSession, table.SchemeKey},
}

func TestAccessSecurity(t *testing.T) {
	d := derivedTable(t, func(tbl *httpwire.Table) {
		tbl.Endpoints = append(tbl.Endpoints,
			jobRow("keys.scoped", "/keys/scoped", httpwire.Access{Class: httpwire.Key, Scope: "read"}),
			jobRow("keys.any", "/keys/any", httpwire.Access{Class: httpwire.Key}))
	})
	doc := tableDoc(t, d)
	for name, want := range map[string]string{
		"users.register": `[]`,
		"notes.read":     `[{"session":[]}]`,
		"keys.scoped":    `[{"key":["read"]}]`,
		"keys.any":       `[{"key":[]}]`,
		"jobs.start":     `[{"key":["operate"]}]`,
	} {
		t.Run(name, func(t *testing.T) {
			if got := jsonOf(t, operationOf(doc, rowNamed(t, d, name))["security"]); got != want {
				t.Errorf("security = %s, want %s", got, want)
			}
		})
	}
	schemes := obj(obj(doc["components"])["securitySchemes"])
	if got, want := jsonOf(t, schemes), `{"key":{"scheme":"bearer","type":"http"},"session":{"in":"cookie","name":"fixture_session","type":"apiKey"}}`; got != want {
		t.Errorf("securitySchemes = %s, want %s", got, want)
	}
}

// moreSchemes adds a scheme of each kind the fixture lacks and three rows
// admitted by them: one by a SchemeNone scheme alone, one by a header key
// or a SchemeNone scheme, one by a client certificate.
func moreSchemes(tbl *httpwire.Table) {
	tbl.Schemes = append(tbl.Schemes,
		httpwire.Scheme{Name: "peer", Kind: httpwire.SchemeNone},
		httpwire.Scheme{Name: "tls", Kind: httpwire.SchemeMutualTLS},
		httpwire.Scheme{Name: "header_key", Kind: httpwire.SchemeAPIKeyHeader, Param: "Fixture-Key"})
	tbl.Endpoints = append(tbl.Endpoints,
		jobRow("peers.read", "/peers", httpwire.Access{Class: httpwire.Session, Schemes: []string{"peer"}}),
		jobRow("peers.keyed", "/peers/keyed", httpwire.Access{Class: httpwire.Key, Scope: "read", Schemes: []string{"header_key", "peer"}}),
		jobRow("tls.read", "/tls", httpwire.Access{Class: httpwire.Session, Schemes: []string{"tls"}}))
}

// TestSchemesFromRows: the document's schemes are the table's typed ones
// (OAS 3.1.0 section 4.8.27), and each row's security is httpwire's
// requirement list for its Access (scheme.go requirements): one
// single-scheme requirement per typed scheme carrying the row's scope, an
// empty one beside them when a SchemeNone scheme also admits.
func TestSchemesFromRows(t *testing.T) {
	d := derivedTable(t, moreSchemes)
	doc := tableDoc(t, d)
	want := `{"header_key":{"in":"header","name":"Fixture-Key","type":"apiKey"},` +
		`"key":{"scheme":"bearer","type":"http"},` +
		`"session":{"in":"cookie","name":"fixture_session","type":"apiKey"},` +
		`"tls":{"type":"mutualTLS"}}`
	if got := jsonOf(t, obj(doc["components"])["securitySchemes"]); got != want {
		t.Errorf("securitySchemes = %s, want %s", got, want)
	}
	for name, want := range map[string]string{
		"peers.read":  `[]`,
		"peers.keyed": `[{"header_key":["read"]},{}]`,
		"tls.read":    `[{"tls":[]}]`,
	} {
		if got := jsonOf(t, operationOf(doc, rowNamed(t, d, name))["security"]); got != want {
			t.Errorf("%s security = %s, want %s", name, got, want)
		}
	}
	t.Run("New starts on the document", func(t *testing.T) {
		tbl := servedTable()
		moreSchemes(tbl)
		bindings := append(productBindings(),
			stub[none, none, none, table.Job]("peers.read"),
			stub[none, none, none, table.Job]("peers.keyed"),
			stub[none, none, none, table.Job]("tls.read"))
		served := derivedTable(t, table.Unkeyed, moreSchemes)
		opts := append(productOptions(t), httpwire.WithSchema([]byte(mustGen(t, tableRegistry(t, served).openapiFile))))
		if _, err := httpwire.New(tbl, bindings, opts...); err != nil {
			t.Errorf("New refused the document:\n%v", err)
		}
	})
	t.Run("a table with no schemes writes none", func(t *testing.T) {
		host, err := httpwire.Derive(hosttable.Table(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := obj(tableDoc(t, host)["components"])["securitySchemes"]; ok {
			t.Errorf("securitySchemes = %v, want none", got)
		}
	})
	t.Run("a scheme no row names is absent", func(t *testing.T) {
		d := derivedTable(t)
		d.Schemes = append(d.Schemes, httpwire.Scheme{Name: "spare", Kind: httpwire.SchemeBearer})
		if got, ok := securitySchemesOf(t, d)["spare"]; ok {
			t.Errorf("securitySchemes declares spare = %v, which no row names", got)
		}
	})
	t.Run("a scheme only a mount row names is present", func(t *testing.T) {
		d := derivedTable(t)
		d.Schemes = append(d.Schemes, httpwire.Scheme{Name: "mount_key", Kind: httpwire.SchemeAPIKeyHeader, Param: "Mount-Key"})
		d.Mounts[0].Rows[0].Access.Schemes = []string{"mount_key"}
		want := `{"in":"header","name":"Mount-Key","type":"apiKey"}`
		if got := jsonOf(t, securitySchemesOf(t, d)["mount_key"]); got != want {
			t.Errorf("securitySchemes mount_key = %s, want %s", got, want)
		}
	})
	t.Run("two names for one mechanism are two components", func(t *testing.T) {
		d := derivedTable(t, func(tbl *httpwire.Table) {
			tbl.Schemes = append(tbl.Schemes,
				httpwire.Scheme{Name: "key_a", Kind: httpwire.SchemeBearer},
				httpwire.Scheme{Name: "key_b", Kind: httpwire.SchemeBearer})
			tbl.Endpoints = append(tbl.Endpoints,
				jobRow("alias.a", "/alias/a", httpwire.Access{Class: httpwire.Key, Scope: "read", Schemes: []string{"key_a"}}),
				jobRow("alias.b", "/alias/b", httpwire.Access{Class: httpwire.Key, Scope: "read", Schemes: []string{"key_b"}}))
		})
		sec := securitySchemesOf(t, d)
		for _, name := range []string{"key_a", "key_b"} {
			if got := jsonOf(t, sec[name]); got != `{"scheme":"bearer","type":"http"}` {
				t.Errorf("securitySchemes %s = %s, want an http bearer", name, got)
			}
		}
	})
	t.Run("a name no scheme declares is refused", func(t *testing.T) {
		d := derivedTable(t)
		i := slices.IndexFunc(d.Endpoints, func(e httpwire.Endpoint) bool { return e.Name == "notes.read" })
		d.Endpoints[i].Access.Schemes = []string{"missing"}
		err := generateErr(t, tableRegistry(t, d))
		if err == nil || !strings.Contains(err.Error(), `notes.read`) || !strings.Contains(err.Error(), `"missing"`) {
			t.Errorf("Generate = %v, want a refusal naming notes.read and \"missing\"", err)
		}
	})
	t.Run("a name declared twice is refused", func(t *testing.T) {
		d := derivedTable(t)
		d.Schemes = append(d.Schemes, httpwire.Scheme{Name: table.SchemeSession, Kind: httpwire.SchemeBearer})
		err := generateErr(t, tableRegistry(t, d))
		if err == nil || !strings.Contains(err.Error(), `"session"`) || !strings.Contains(err.Error(), "twice") {
			t.Errorf("Generate = %v, want a refusal naming \"session\" declared twice", err)
		}
	})
}

// securitySchemesOf is the components.securitySchemes of d's document.
func securitySchemesOf(t *testing.T, d *httpwire.Table) map[string]any {
	t.Helper()
	return obj(obj(tableDoc(t, d)["components"])["securitySchemes"])
}

// TestDeriveRefusesUnusedScheme holds httpwire to refusing a scheme no row
// accepts, which is why wiregen writes only the schemes rows name and never
// refuses an unused one itself.
func TestDeriveRefusesUnusedScheme(t *testing.T) {
	t.Skip("httpwire's Derive refuses an unused scheme from its first train-1 tag; enabled when go.mod requires that tag")
	tbl := hosttable.Table()
	tbl.Schemes = append(tbl.Schemes, httpwire.Scheme{Name: "spare", Kind: httpwire.SchemeBearer})
	_, err := httpwire.Derive(tbl, nil)
	if want := `scheme "spare" is accepted by no row`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Derive = %v, want an error holding %s", err, want)
	}
}

func TestAccessExtension(t *testing.T) {
	s := httpwire.Session
	d := derivedTable(t, func(tbl *httpwire.Table) {
		tbl.Endpoints = append(tbl.Endpoints,
			jobRow("flags.recent", "/flags/recent", httpwire.Access{Class: s, RecentAuth: true}),
			jobRow("flags.https", "/flags/https", httpwire.Access{Class: s, HTTPS: true}),
			jobRow("flags.passive", "/flags/passive", httpwire.Access{Class: s, Passive: true}),
			jobRow("flags.person", "/flags/person", httpwire.Access{Class: s, PersonOnly: true}),
			jobRow("flags.scope", "/flags/scope", httpwire.Access{Class: httpwire.Key, Scope: "read"}))
	})
	doc := tableDoc(t, d)
	for name, want := range map[string]string{
		"notes.read":     `{"class":"session"}`,
		"users.register": `{"class":"public"}`,
		"jobs.start":     `{"class":"scoped","scope":"operate"}`,
		"flags.recent":   `{"class":"session","recent_auth":true}`,
		"flags.https":    `{"class":"session","https":true}`,
		"flags.passive":  `{"class":"session","passive":true}`,
		"flags.person":   `{"class":"session","person_only":true}`,
		"flags.scope":    `{"class":"key","scope":"read"}`,
		"files.get":      `{"class":"session"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got := jsonOf(t, operationOf(doc, rowNamed(t, d, name))["x-access"]); got != want {
				t.Errorf("x-access = %s, want %s", got, want)
			}
		})
	}
}

// personOnlyText is the reach DESIGN gives a person-only action.
const personOnlyText = "Reachable only by a person's session, stepped up where the row asks for recent authentication or the action steps up, or by the owner over the app's admin socket; never by an API key."

func TestPersonOnlyExtension(t *testing.T) {
	d := derivedTable(t, func(tbl *httpwire.Table) {
		tbl.Endpoints = append(tbl.Endpoints,
			httpwire.Endpoint{
				Name: "secrets.retarget", Method: http.MethodPost, Path: "/secrets/retarget", Summary: "S", Description: "D.",
				Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}}, PersonActions: []string{httpwire.PersonSecretRetarget},
			},
			jobRow("flags.person", "/flags/person", httpwire.Access{Class: httpwire.Session, PersonOnly: true}))
	})
	doc := tableDoc(t, d)
	for name, actions := range map[string]string{
		"keys.rotate":      `["key_rotate"]`,
		"secrets.retarget": `["secret_retarget"]`,
		"flags.person":     `[]`,
	} {
		t.Run(name, func(t *testing.T) {
			want := `{"actions":` + actions + `,"description":` + jsonOf(t, personOnlyText) + `}`
			if got := jsonOf(t, operationOf(doc, rowNamed(t, d, name))["x-person-only"]); got != want {
				t.Errorf("x-person-only = %s, want %s", got, want)
			}
		})
	}
	t.Run("a plain row", func(t *testing.T) {
		if v, ok := operationOf(doc, rowNamed(t, d, "notes.read"))["x-person-only"]; ok {
			t.Errorf("notes.read carries x-person-only %v", v)
		}
	})
}

func TestShownOnce(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, c := range []struct {
		row  string
		want bool
	}{
		{"keys.rotate", true},
		{"notes.recent", false},
		{"notes.read", false},
	} {
		t.Run(c.row, func(t *testing.T) {
			v, ok := operationOf(doc, rowNamed(t, d, c.row))["x-shown-once"]
			switch {
			case c.want && v != true:
				t.Errorf("x-shown-once = %v, want true", v)
			case !c.want && ok:
				t.Errorf("x-shown-once = %v, want absent", v)
			}
		})
	}
}

// TestNoReaderOnlyExtensions pins that a Personal row and a stream's event
// Readers add no member to the document: no consumer reads them.
func TestNoReaderOnlyExtensions(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, c := range []struct{ row, member string }{
		{"notes.recent", "x-personal"},
		{"events.stream", "x-events-access"},
	} {
		t.Run(c.row+" "+c.member, func(t *testing.T) {
			if v, ok := operationOf(doc, rowNamed(t, d, c.row))[c.member]; ok {
				t.Errorf("%s carries %s %v", c.row, c.member, v)
			}
		})
	}
}

func TestReasonsExtension(t *testing.T) {
	d := derivedTable(t)
	r := tableRegistry(t, d)
	doc := decodeDoc(t, mustGen(t, r.openapiFile))
	want := `{"bad_body":{"listed":["text"],"open":true},"note_missing":{"listed":["deleted","archived"]}}`
	if got := jsonOf(t, operationOf(doc, rowNamed(t, d, "notes.save"))["x-reasons"]); got != want {
		t.Errorf("notes.save x-reasons = %s, want %s", got, want)
	}
	if v, ok := operationOf(doc, rowNamed(t, d, "notes.read"))["x-reasons"]; ok {
		t.Errorf("notes.read carries x-reasons %v", v)
	}
	client := mustGen(t, r.clientFile)
	iface := "export interface NotesSaveReasons {\n  readonly note_missing: \"deleted\" | \"archived\";\n  readonly bad_body: \"text\" | (string & {});\n}\n"
	if !strings.Contains(client, iface) {
		t.Errorf("the client holds no\n%s\nin:\n%s", iface, client)
	}
	if strings.Contains(client, "NotesReadReasons") {
		t.Error("the client writes a reasons interface for a row with no Reasons")
	}
}

func TestClientFloorHeader(t *testing.T) {
	headerSchema := map[string]any{"type": "string", "pattern": httpwire.PatternHeader}
	t.Run("with a ClientHeader", func(t *testing.T) {
		d := derivedTable(t)
		doc := tableDoc(t, d)
		if doc["x-client-floor"] != "Fixture-Version" {
			t.Errorf("x-client-floor = %v, want Fixture-Version", doc["x-client-floor"])
		}
		for _, ep := range tableRows(d) {
			p := headerParam(operationOf(doc, &ep), "Fixture-Version")
			if p == nil || p["required"] != false || jsonOf(t, p["schema"]) != jsonOf(t, headerSchema) {
				t.Errorf("%s Fixture-Version parameter = %v, want an optional printable string", ep.Name, p)
			}
		}
	})
	t.Run("without one", func(t *testing.T) {
		d := derivedTable(t, func(tbl *httpwire.Table) { tbl.ClientHeader = "" })
		doc := tableDoc(t, d)
		if v, ok := doc["x-client-floor"]; ok {
			t.Errorf("x-client-floor = %v, want absent", v)
		}
		for _, ep := range tableRows(d) {
			if p := headerParam(operationOf(doc, &ep), "Fixture-Version"); p != nil {
				t.Errorf("%s has a floor header %v", ep.Name, p)
			}
		}
	})
	// Derive refuses a ClientHeader httpwire owns (its docs/binder.md);
	// Generate refuses one too, for a table edited after Derive.
	for _, h := range []string{"wire-version", "Idempotency-Key", "IF-MATCH", "if-none-match"} {
		t.Run("a ClientHeader of "+h, func(t *testing.T) {
			tbl := table.Table()
			tbl.ClientHeader = h
			_, err := httpwire.Derive(tbl, table.GuardCodes)
			if want := `ClientHeader "` + h + `" names a header httpwire or the platform owns`; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Derive = %v, want a refusal %q", err, want)
			}
			d := derivedTable(t)
			d.ClientHeader = h
			_, err = tableRegistry(t, d).openapiFile(t.Context())
			if want := `ClientHeader "` + h + `"`; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Generate = %v, want a refusal naming %s", err, want)
			}
		})
	}
}

func TestWireVersionHeaderOnWrites(t *testing.T) {
	n := len(httpwire.WireVersion([]byte(`{}`)))
	want := jsonOf(t, map[string]any{"type": "string", "minLength": n, "maxLength": n, "pattern": httpwire.PatternHeader})
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			p := headerParam(operationOf(doc, &ep), "Wire-Version")
			if ep.Method == http.MethodGet {
				if p != nil {
					t.Errorf("a read takes Wire-Version: %v", p)
				}
				return
			}
			// httpwire's wireCheck refuses a Keyed write naming no
			// Wire-Version, and New wants the header required on its operation.
			if p == nil || p["required"] != ep.Keyed || jsonOf(t, p["schema"]) != want {
				t.Errorf("Wire-Version = %v, want required %v with schema %s", p, ep.Keyed, want)
			}
		})
	}
}

func TestIfMatchHeaderRequired(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			p := headerParam(operationOf(doc, &ep), "If-Match")
			switch {
			case !ep.IfMatch && p != nil:
				t.Errorf("a row that is not IfMatch takes If-Match: %v", p)
			case ep.IfMatch && (p == nil || p["required"] != true || jsonOf(t, p["schema"]) != `{"type":"string"}`):
				t.Errorf("If-Match = %v, want required, a string with no pattern", p)
			}
		})
	}
}

// The Idempotency-Key value is an RFC 9651 String around a 1 to 255
// character key (httpwire's idempotencyKeyOf): two quotes, and each key
// character one byte or, a quote or backslash, two.
func TestIdempotencyKeyHeaderRequired(t *testing.T) {
	want := jsonOf(t, map[string]any{"type": "string", "minLength": 1 + 2, "maxLength": 255*2 + 2, "pattern": httpwire.PatternHeader})
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			p := headerParam(operationOf(doc, &ep), "Idempotency-Key")
			switch {
			case !ep.Keyed && p != nil:
				t.Errorf("a row that is not Keyed takes Idempotency-Key: %v", p)
			case ep.Keyed && (p == nil || p["required"] != true || jsonOf(t, p["schema"]) != want):
				t.Errorf("Idempotency-Key = %v, want required with schema %s", p, want)
			}
		})
	}
}
