package wiregen_test

import (
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// fixtureSession is the product fixture's session access.
var fixtureSession = httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}}

// extraRows answers fresh rows over the product fixture's types that the
// fixture itself leaves out, since it holds one row per kind and access
// class; a test that needs one adds it to its own table with withRowsNamed.
func extraRows() []httpwire.Endpoint {
	return []httpwire.Endpoint{
		{
			Name: "notes.list", Method: http.MethodGet, Path: "/notes", Summary: "List notes", Description: "Lists the notes, a page at a time.",
			Query: reflect.TypeFor[table.NotesQuery](), Response: reflect.TypeFor[httpwire.List[table.Note]](), List: true, Access: fixtureSession, Changes: []string{"notes"}, Searches: []string{"text", "label"},
		},
		{
			Name: "notes.audit", Method: http.MethodGet, Path: "/notes/{id}/audit", Summary: "Audit a note", Description: "Reads a note as another person.",
			Params: reflect.TypeFor[table.NoteParams](), Headers: reflect.TypeFor[table.AuditHeaders](), Response: reflect.TypeFor[table.Note](), Access: fixtureSession,
		},
		{
			Name: "notes.save", Method: http.MethodPut, Path: "/notes/{id}", Summary: "Save a note", Description: "Saves a note read at its tag.",
			Params: reflect.TypeFor[table.NoteParams](), Request: reflect.TypeFor[table.NoteBody](), Response: reflect.TypeFor[table.Note](),
			Access: fixtureSession, Codes: []errcode.Code{"note_missing"}, IfMatch: true,
			Reasons: map[errcode.Code]httpwire.ReasonSet{
				"note_missing": {Listed: []string{"deleted", "archived"}},
				"bad_body":     {Listed: []string{"text"}, Open: true},
			},
		},
		{
			Name: "notes.delete", Method: http.MethodDelete, Path: "/notes/{id}", Summary: "Remove a note", Description: "Removes a note.",
			Params: reflect.TypeFor[table.NoteParams](), Access: fixtureSession,
		},
		{
			Name: "notes.attach", Method: http.MethodPost, Path: "/notes/{id}/attach", Summary: "Attach an image", Description: "Attaches a PNG or JPEG image to a note.",
			Params: reflect.TypeFor[table.NoteParams](), RequestTypes: []string{"image/png", "image/jpeg"}, Response: reflect.TypeFor[table.Note](), Access: fixtureSession,
		},
		{
			Name: "covers.save", Method: http.MethodPut, Path: "/covers/{id}", Summary: "Replace a cover", Description: "Stores a note's cover as a WebP image.",
			Params: reflect.TypeFor[table.NoteParams](), RequestTypes: []string{"image/webp"}, Access: fixtureSession, IfMatch: true,
		},
		{
			Name: "notes.recent", Method: http.MethodGet, Path: "/recent", Summary: "Recent notes", Description: "Lists the latest notes, or none.",
			Response: reflect.TypeFor[[]table.Note](), Access: fixtureSession, Successes: []httpwire.Success{{Status: http.StatusNoContent}}, Personal: true,
		},
		{
			Name: "jobs.import", Method: http.MethodPost, Path: "/jobs/import", Summary: "Import jobs", Description: "Starts an import, kept a day.",
			Request: reflect.TypeFor[table.JobStart](), Response: reflect.TypeFor[table.Job](), Status: http.StatusAccepted,
			Access: fixtureSession, Keyed: true, Window: 24 * time.Hour,
		},
		{
			Name: "notes.import", Method: http.MethodPost, Path: "/notes/import", Summary: "Import notes", Description: "Imports notes, which the list then shows.",
			Request: reflect.TypeFor[table.NoteBody](), Response: reflect.TypeFor[table.Note](), Access: fixtureSession, Keyed: true,
		},
		{
			Name: "archive.export", Method: http.MethodGet, Path: "/archive/export", Summary: "Export", Description: "Exports an archive.",
			Kind: httpwire.Raw, ContentTypes: []string{"application/zip", "application/gzip"}, Access: fixtureSession,
		},
		{
			Name: "keys.rotate", Method: http.MethodPost, Path: "/keys/rotate", Summary: "Rotate the key", Description: "Rotates the API key and answers it once.",
			Response: reflect.TypeFor[table.KeySecret](), ShownOnce: true, PersonActions: []string{"key_rotate"},
			Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}, PersonOnly: true, RecentAuth: httpwire.RecentFullSignIn},
		},
		{
			Name: "session.sign_in", Method: http.MethodPost, Path: "/session/sign-in", Summary: "Sign in", Description: "Signs in and sets the session cookie.",
			Request: reflect.TypeFor[table.Registration](), Kind: httpwire.Raw, ContentTypes: []string{"text/plain"},
			Access: httpwire.Access{Class: httpwire.Public}, SetsCredential: true,
		},
		{
			Name: "session.callback", Method: http.MethodGet, Path: "/session/callback", Summary: "Finish signing in", Description: "Sets the session cookie and redirects home.",
			Kind: httpwire.Redirect, Status: http.StatusSeeOther, Access: httpwire.Access{Class: httpwire.Public}, SetsCredential: true,
		},
		{
			Name: "session.ticket", Method: http.MethodGet, Path: "/session/ticket", Summary: "Redeem a ticket", Description: "Sets the session cookie a mailed link carries.",
			Kind: httpwire.Raw, ContentTypes: []string{"text/plain"}, Access: httpwire.Access{Class: httpwire.Public}, SetsCredential: true,
		},
		catalogRow(),
	}
}

// catalogRow is DescriptionAdapter's API catalog row, served at
// /.well-known/api-catalog outside the Prefix, as a row of the table
// itself: the generator-only fixtures list it without the adapter.
func catalogRow() httpwire.Endpoint {
	eps := httpwire.DescriptionAdapter().Endpoints
	ep := eps[slices.IndexFunc(eps, func(ep httpwire.Endpoint) bool { return ep.Name == httpwire.APICatalogRow })]
	ep.Adapter = ""
	return ep
}

// withRowsNamed answers an edit adding the named extraRows to a fixture
// table, in extraRows' order.
func withRowsNamed(names ...string) func(*httpwire.Table) {
	return func(tbl *httpwire.Table) {
		for _, ep := range extraRows() {
			if slices.Contains(names, ep.Name) {
				tbl.Endpoints = append(tbl.Endpoints, ep)
			}
		}
	}
}
