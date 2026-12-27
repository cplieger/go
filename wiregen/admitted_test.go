package wiregen_test

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// withDoor lists adapter door, whose one row signs in and admits its own
// callers.
func withDoor(tbl *httpwire.Table) {
	tbl.Adapters = append(tbl.Adapters, httpwire.AdapterUse{Admits: true, Mount: []string{"door.enter"}, Adapter: &httpwire.Adapter{
		Name: "door",
		Endpoints: []httpwire.Endpoint{{
			Name: "door.enter", Method: http.MethodPost, Path: "/door/enter", Summary: "Sign in", Description: "Signs in.",
			Response: reflect.TypeFor[table.DoorTicket](), Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}},
			SetsCredential: true, Adapter: "door",
		}},
		Bindings: []httpwire.Binding{httpwire.BindHandler("door.enter", http.NotFoundHandler())},
	}})
}

// doorRegistry is tableRegistry with the enum only the door's row holds,
// which the document needs registered.
func doorRegistry(t *testing.T, d *httpwire.Table) *testRegistry {
	r := tableRegistry(t, d)
	r.Enums = append(r.Enums, wiregen.StringEnum[table.DoorRow]())
	return r
}

// onlyTheDoor is the fixture table with adapter door's row alone.
func onlyTheDoor(tbl *httpwire.Table) {
	withDoor(tbl)
	tbl.Endpoints, tbl.Areas, tbl.Sources, tbl.Kinds = nil, nil, nil, nil
	tbl.Schemes = slices.DeleteFunc(tbl.Schemes, func(s httpwire.Scheme) bool { return s.Name != table.SchemeSession })
}

// A table whose adapters admit every row still has a client module, which
// holds the version that their libraries' clients send.
func TestATableOfAdmittedRowsAloneHasItsVersion(t *testing.T) {
	r := doorRegistry(t, derivedTable(t, onlyTheDoor))
	version := "1.0"
	client := mustGen(t, r.clientFile)
	for _, want := range []string{`export const WIRE_VERSION = "` + version + `"`, "export const ENDPOINTS = {"} {
		if !strings.Contains(client, want) {
			t.Errorf("the client does not hold %q:\n%s", want, client)
		}
	}
}

// The document states a row its adapter admits like any other, and says who
// admits it.
func TestTheDocumentSaysWhoAdmitsARow(t *testing.T) {
	d := derivedTable(t, withDoor)
	doc := decodeDoc(t, mustGen(t, doorRegistry(t, d).openapiFile))
	for i := range d.Endpoints {
		ep := &d.Endpoints[i]
		got, want := operationOf(doc, ep)["x-admitted-by"], any(nil)
		if ep.Name == "door.enter" {
			want = "door"
		}
		if got != want {
			t.Errorf("%s: x-admitted-by = %v, want %v", ep.Name, got, want)
		}
		// The adapter's handler gets the body whole, so no limit is stated.
		_, limited := operationOf(doc, ep)["x-max-body-bytes"]
		if takes := ep.Request != nil || len(ep.RequestTypes) > 0; limited != (takes && want == nil) {
			t.Errorf("%s: x-max-body-bytes is stated: %v, want it only for a body the binder reads", ep.Name, limited)
		}
	}
	expect := headerParams(t, doc, "/api/door/enter", "post")["Account-Expect"]
	if text, _ := expect["description"].(string); expect["required"] != false || !strings.Contains(text, "The adapter door reads it") {
		t.Errorf("Account-Expect on the sign-in row = %v, want it stated, not required and read by the adapter", expect)
	}
	page, err := doorRegistry(t, d).file(t.Context(), "reference Markdown")
	if err != nil {
		t.Fatal(err)
	}
	if want := "`door`, which decides itself who may call this"; !strings.Contains(page, want) {
		t.Errorf("the reference does not say %q", want)
	}
}

// The TS files hold nothing of such a row, while the document they are built
// for holds it, and the client keeps that document's version.
func TestTheClientLeavesOutARowItsAdapterAdmits(t *testing.T) {
	r := doorRegistry(t, derivedTable(t, withDoor))
	doc := mustGen(t, r.openapiFile)
	for _, name := range []string{"DoorTicket", "DoorSeat", "front"} {
		if !strings.Contains(doc, name) {
			t.Fatalf("the document lacks %s of the row's answer", name)
		}
	}
	client := mustGen(t, r.clientFile)
	if want := `export const WIRE_VERSION = "` + "1.0" + `"`; !strings.Contains(client, want) {
		t.Errorf("the client does not hold %s, the version of the document written beside it", want)
	}
	types := mustGen(t, r.typesFile)
	files := map[string]string{"client": client, "types": types, "decoders": mustGen(t, r.decodersFile)}
	for _, role := range []string{"arbitraries", "manifest"} {
		file, err := r.file(t.Context(), role)
		if err != nil {
			t.Fatal(err)
		}
		files[role] = file
	}
	for role, file := range files {
		for _, name := range []string{"DoorTicket", "DoorSeat", "DoorRow", "doorEnter", "door/enter"} {
			if strings.Contains(file, name) {
				t.Errorf("%s holds %s", role, name)
			}
		}
	}
	if without := mustGen(t, tableRegistry(t, derivedTable(t)).typesFile); types != without {
		t.Error("the types file changed with the adapter's row")
	}
}

// A type listed for its own sake keeps an enum that otherwise only an
// admitted row reaches.
func TestAListedTypeKeepsWhatAnAdmittedRowReachesToo(t *testing.T) {
	r := doorRegistry(t, derivedTable(t, withDoor))
	r.Types = append(r.Types, wiregen.TypeRef[table.DoorPlan]())
	types := mustGen(t, r.typesFile)
	for _, name := range []string{"DoorPlan", "DoorRow"} {
		if !strings.Contains(types, name) {
			t.Errorf("the types file lacks %s, which the registry lists or its listed type holds", name)
		}
	}
	if strings.Contains(types, "DoorTicket") {
		t.Error("the types file holds the type of a row it leaves out")
	}
}

// Generate writes the document with every row and the TS files without the
// admitted ones, and refuses a stale TS file as on any table.
func TestGenerateWritesBothPasses(t *testing.T) {
	dir := t.TempDir()
	ts, doc := filepath.Join(dir, "wire"), filepath.Join(dir, "openapi.json")
	if err := os.Mkdir(ts, 0o755); err != nil {
		t.Fatal(err)
	}
	r := &wiregen.Registry{Table: derivedTable(t, withDoor), OpenAPI: fixtureInfo(), Enums: doorRegistry(t, derivedTable(t, withDoor)).Enums}
	opts := []wiregen.Option{wiregen.WithTSDir(ts), wiregen.WithOpenAPIFiles(doc), refFiles(dir)}
	if err := r.Generate(t.Context(), opts...); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	for path, want := range map[string]bool{doc: true, filepath.Join(ts, "client.gen.ts"): false, filepath.Join(ts, "types.gen.ts"): false} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), "DoorTicket"); got != want {
			t.Errorf("%s holds DoorTicket: %v, want %v", filepath.Base(path), got, want)
		}
	}
	if err := os.WriteFile(filepath.Join(ts, "old.gen.ts"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Generate(t.Context(), opts...); err == nil || !strings.Contains(err.Error(), "old.gen.ts") {
		t.Errorf("Generate = %v, want a refusal naming the stale file", err)
	}
}

// A TSNames key may name a type only the document reaches.
func TestATypeOfAnAdmittedRowTakesATSName(t *testing.T) {
	r := doorRegistry(t, derivedTable(t, withDoor))
	r.TSNames = map[wiregen.Type]string{wiregen.TypeRef[table.DoorTicket](): "SignInTicket"}
	if doc := mustGen(t, r.openapiFile); !strings.Contains(doc, "SignInTicket") {
		t.Error("the document does not use the type's TSNames name")
	}
	if types := mustGen(t, r.typesFile); strings.Contains(types, "SignInTicket") {
		t.Error("the types file holds the type of a row it leaves out")
	}
}
