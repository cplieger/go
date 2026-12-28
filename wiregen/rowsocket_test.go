package wiregen_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// screens is the fixture table with a socket of each kind of access.
func screens(t *testing.T) *httpwire.Table {
	t.Helper()
	return derivedTable(t, addScreens)
}

func addScreens(tb *httpwire.Table) {
	open := func(name string, a httpwire.Access) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Kind: httpwire.Socket, Method: http.MethodGet, Path: "/" + strings.ReplaceAll(name, ".", "/"), Summary: "Open a screen", Description: "Opens a screen.", Access: a,
		}
	}
	own, both := open("screens.open", fixtureSession), open("screens.both", httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"})
	own.Path, own.Params = "/screens/{id}/open", reflect.TypeFor[table.NoteParams]()
	tb.Endpoints = append(tb.Endpoints, own, both, open("screens.shown", httpwire.Access{Class: httpwire.Public}))
}

// New holds the document to the table, each parameter and code of a row.
func TestTheDocumentOfASocketStartsTheBinder(t *testing.T) {
	tb := table.Table()
	addScreens(tb)
	p := newProduct()
	bs := p.bindings()
	for _, name := range []string{"screens.both", "screens.shown"} {
		bs = append(bs, httpwire.BindSocket(name, func(context.Context, httpwire.NoParts) error { return nil }, func(http.ResponseWriter, *http.Request, httpwire.NoParts) {}))
	}
	type one = httpwire.Call[table.NoteParams, httpwire.None, httpwire.None, httpwire.None]
	bs = append(bs, httpwire.BindSocket("screens.open", func(context.Context, one) error { return nil }, func(http.ResponseWriter, *http.Request, one) {}))
	doc := generatedDoc(t, described(tb), table.GuardCodes)
	free := httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return func() {}, nil })
	if _, err := httpwire.New(tb, bs, append(p.options(t), httpwire.WithSchema(doc), free)...); err != nil {
		t.Errorf("New refuses the document generated for it: %v", err)
	}
}

// The expected words come from httpwire: a page names its account in the
// address of a socket, and Derive makes the check that says why it did not open.
func TestTheDocumentHasASocketAndItsCheck(t *testing.T) {
	d := screens(t)
	doc := tableDoc(t, d)
	op := operationOf(doc, rowNamed(t, d, "screens.open"))
	if got := jsonOf(t, op["x-check"]); got != `{"operation":"screens.open.check"}` {
		t.Errorf("x-check is %s", got)
	}
	if got := jsonOf(t, obj(op["responses"])["101"]); got != `{"description":"The connection is a WebSocket from here on."}` {
		t.Errorf("101 is %s", got)
	}
	for name, want := range map[string]string{
		"screens.open": "account_expect in query, required", "screens.open.check": "Account-Expect in header, required",
		"screens.both": "account_expect in query", "screens.both.check": "Account-Expect in header",
		"screens.shown": "", "screens.shown.check": "",
	} {
		got := ""
		ps, _ := operationOf(doc, rowNamed(t, d, name))["parameters"].([]any)
		for _, p := range ps {
			if n, _ := obj(p)["name"].(string); strings.EqualFold(strings.ReplaceAll(n, "-", "_"), httpwire.AccountParam) {
				got = n + " in " + obj(p)["in"].(string)
				if obj(p)["required"] == true {
					got += ", required"
				}
			}
		}
		if got != want {
			t.Errorf("%s names its account by %q, want %q", name, got, want)
		}
	}
}

func TestTheClientGivesTheAddressOfASocket(t *testing.T) {
	client := mustGen(t, tableRegistry(t, screens(t)).clientFile)
	for _, want := range []string{
		"export function screensOpenAddress(args: ScreensOpenArgs, account: string): string | undefined {",
		"export function screensBothAddress(account: string | undefined): string | undefined {",
		"export function screensShownAddress(): string | undefined {",
		"export function screensOpenCheck(args: ScreensOpenCheckArgs, opts?: ClientOpts): ",
	} {
		if !strings.Contains(client, want) {
			t.Errorf("the client has no %s", want)
		}
	}
	if strings.Contains(client, "function screensOpen(") {
		t.Error("the client has a call for a socket, which no call opens")
	}
}
