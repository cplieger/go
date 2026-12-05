// Package table holds a fixture httpwire table, one row per kind and
// feature, and the wire types its rows name.
package table

import (
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// NoteID is a note's path value.
type NoteID string

// MaxBytes bounds a note id.
func (NoteID) MaxBytes() int { return 64 }

// FileName is a mounted file's path value.
type FileName string

// MaxBytes bounds a file name.
func (FileName) MaxBytes() int { return 255 }

// NoteParams names a note's path wildcard.
type NoteParams struct {
	ID NoteID `json:"id"`
}

// FileParams names a mounted file's path wildcard.
type FileParams struct {
	Name FileName `json:"name"`
}

// Label is one label a note list filters by.
type Label string

// MaxBytes bounds a label.
func (Label) MaxBytes() int { return 32 }

// Labels is a note list's label filter, sent once per label.
type Labels []Label

// MaxItems bounds the labels one list names.
func (Labels) MaxItems() int { return 8 }

// NotesQuery is the note list's query: a page and a label filter.
type NotesQuery struct {
	Labels Labels `json:"label,omitempty"`
	httpwire.Page
}

// BodyQuery is a query whose one field is named body.
type BodyQuery struct {
	Body Label `json:"body"`
}

// SortColumn is the column a sorted list orders by.
type SortColumn int32

func (SortColumn) Range() (lo, hi int64) { return 0, 7 }

// SpelledQuery is a query whose wire names spell no TS identifier, as a
// document may carry.
type SpelledQuery struct {
	SortBy     SortColumn `json:"sort-by,omitempty"`
	IncludeOld bool       `json:"include-old,omitempty"`
}

// Note is a note as a read answers it, with the tag a save names.
type Note struct {
	ID   string       `json:"id"`
	Text string       `json:"text"`
	Tag  httpwire.Tag `json:"tag"`
}

// NoteBody is a note save's body.
type NoteBody struct {
	Text string `json:"text"`
}

// JobStart is a job start's body.
type JobStart struct {
	Kind string `json:"kind"`
}

// Job is a started job.
type Job struct {
	ID string `json:"id"`
}

// Registration is a sign-up's body.
type Registration struct {
	Name string `json:"name"`
}

// User is a registered user.
type User struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// KeySecret is a rotated key, shown once.
type KeySecret struct {
	Key string `json:"key"`
}

// NoteChanged is the stream's event data.
type NoteChanged struct {
	ID string `json:"id"`
}

// Remediations of the fixture's own codes.
const (
	NoteMissingRemediation = "Read the note list again; this note is gone."
	JobBusyRemediation     = "Wait for the running job to end, then start again."
)

// The fixture's schemes: a session cookie and an API key as a bearer token.
const (
	SchemeSession = "session"
	SchemeKey     = "key"
)

var session = httpwire.Access{Class: httpwire.Session, Schemes: []string{SchemeSession}}

// Catalog is httpwire's catalog with the fixture's codes and its guard's.
func Catalog() *httpwire.Catalog {
	c := httpwire.NewCatalog()
	for code, s := range map[httpserver.ErrorCode]httpserver.CodeSpec{
		"note_missing":   {Status: http.StatusNotFound, Remediation: NoteMissingRemediation},
		"job_busy":       {Status: http.StatusConflict, Remediation: JobBusyRemediation, NoEffect: true},
		"auth_required":  {Status: http.StatusUnauthorized, Remediation: "Sign in, then retry.", NoEffect: true},
		"auth_forbidden": {Status: http.StatusForbidden, Remediation: "Use a key with the scope this needs.", NoEffect: true},
	} {
		if err := c.Add(code, s); err != nil {
			panic(err)
		}
	}
	// New refuses a guard code the catalog does not flag PreLookup: the
	// guard answers it before a Keyed row's slot is read.
	for _, code := range []httpserver.ErrorCode{"auth_required", "auth_forbidden"} {
		if err := c.SetPreLookup(code); err != nil {
			panic(err)
		}
	}
	return c
}

// GuardCodes is the fixture guard's codes for an Access.
func GuardCodes(a httpwire.Access) []httpserver.ErrorCode {
	switch a.Class {
	case httpwire.Session:
		return []httpserver.ErrorCode{"auth_required"}
	case httpwire.Key, httpwire.Scoped:
		return []httpserver.ErrorCode{"auth_required", "auth_forbidden"}
	}
	return nil
}

// Table answers a fresh, underived fixture table.
func Table() *httpwire.Table {
	return &httpwire.Table{
		Catalog: Catalog(),
		Prefix:  "/api",
		// ClientHeader names a client version floor's header.
		ClientHeader: "Fixture-Version",
		Schemes: []httpwire.Scheme{
			{Name: SchemeSession, Kind: httpwire.SchemeAPIKeyCookie, Param: "fixture_session"},
			{Name: SchemeKey, Kind: httpwire.SchemeBearer},
		},
		Sources: []httpwire.FeedSource{{Name: "store", Log: true}},
		Kinds:   []httpwire.FeedKind{{Name: "notes", Source: "store"}},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "notes.list", Method: http.MethodGet, Path: "/notes", Summary: "List notes", Description: "Lists the notes, a page at a time.",
				Query: reflect.TypeFor[NotesQuery](), Response: reflect.TypeFor[httpwire.List[Note]](), List: true, Access: session, Changes: []string{"notes"},
			},
			{
				Name: "notes.read", Method: http.MethodGet, Path: "/notes/{id}", Summary: "Read a note", Description: "Reads one note.",
				Params: reflect.TypeFor[NoteParams](), Response: reflect.TypeFor[Note](), Access: session, Codes: []httpserver.ErrorCode{"note_missing"},
			},
			{
				Name: "notes.save", Method: http.MethodPut, Path: "/notes/{id}", Summary: "Save a note", Description: "Saves a note read at its tag.",
				Params: reflect.TypeFor[NoteParams](), Request: reflect.TypeFor[NoteBody](), Response: reflect.TypeFor[Note](),
				Access: session, Codes: []httpserver.ErrorCode{"note_missing"}, IfMatch: true,
				Reasons: map[httpserver.ErrorCode]httpwire.ReasonSet{
					"note_missing": {Listed: []string{"deleted", "archived"}},
					"bad_body":     {Listed: []string{"text"}, Open: true},
				},
			},
			{
				Name: "notes.remove", Method: http.MethodDelete, Path: "/notes/{id}", Summary: "Remove a note", Description: "Removes a note.",
				Params: reflect.TypeFor[NoteParams](), Access: session,
			},
			{
				Name: "notes.recent", Method: http.MethodGet, Path: "/recent", Summary: "Recent notes", Description: "Lists the latest notes, or none.",
				Response: reflect.TypeFor[[]Note](), Access: session, Successes: []httpwire.Success{{Status: http.StatusNoContent}}, Personal: true,
			},
			{
				Name: "jobs.start", Method: http.MethodPost, Path: "/jobs", Summary: "Start a job", Description: "Starts a job.",
				Request: reflect.TypeFor[JobStart](), Response: reflect.TypeFor[Job](), Status: http.StatusAccepted,
				Access: httpwire.Access{Class: httpwire.Scoped, Scope: "operate", Schemes: []string{SchemeKey}}, Codes: []httpserver.ErrorCode{"job_busy"}, Keyed: true,
			},
			{
				Name: "jobs.import", Method: http.MethodPost, Path: "/jobs/import", Summary: "Import jobs", Description: "Starts an import, kept a day.",
				Request: reflect.TypeFor[JobStart](), Response: reflect.TypeFor[Job](), Status: http.StatusAccepted,
				Access: session, Keyed: true, Window: 24 * time.Hour,
			},
			{
				Name: "notes.import", Method: http.MethodPost, Path: "/notes/import", Summary: "Import notes", Description: "Imports notes, which the list then shows.",
				Request: reflect.TypeFor[NoteBody](), Response: reflect.TypeFor[Note](), Access: session, Keyed: true, Result: "notes.list",
			},
			{
				Name: "users.register", Method: http.MethodPost, Path: "/users", Summary: "Register", Description: "Registers a user, or answers the one already registered.",
				Request: reflect.TypeFor[Registration](), Response: reflect.TypeFor[User](), Status: http.StatusCreated,
				Successes: []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[User]()}}, Access: httpwire.Access{Class: httpwire.Public},
			},
			{
				Name: "archive.export", Method: http.MethodGet, Path: "/archive", Summary: "Export", Description: "Exports an archive.",
				Kind: httpwire.Raw, ContentTypes: []string{"application/zip", "application/gzip"}, Access: session,
			},
			{
				Name: "covers.get", Method: http.MethodGet, Path: "/covers/{id}", Summary: "Read a cover", Description: "Reads a note's cover image, or answers that the held one is current.",
				Params: reflect.TypeFor[NoteParams](), Kind: httpwire.Raw, ContentTypes: []string{"image/jpeg", "image/png"}, Conditional: true, Access: session,
			},
			{
				Name: "auth.sso", Method: http.MethodGet, Path: "/auth/sso", Summary: "Sign in elsewhere", Description: "Redirects to the identity provider.",
				Kind: httpwire.Redirect, Status: http.StatusSeeOther, Access: httpwire.Access{Class: httpwire.Public},
			},
			{
				Name: "events.stream", Method: http.MethodGet, Path: "/events", Summary: "Events", Description: "Streams the note events.",
				Kind: httpwire.Stream, Access: session,
				Events: []httpwire.Event{
					{Name: "note_changed", Data: reflect.TypeFor[NoteChanged](), Readers: httpwire.Access{Class: httpwire.Session}},
					{Name: "job_done", Data: reflect.TypeFor[Job](), Readers: httpwire.Access{Class: httpwire.Key, Scope: "read"}},
					{Name: "heartbeat", Data: reflect.TypeFor[NoteChanged]()},
				},
			},
			{
				Name: "keys.rotate", Method: http.MethodPost, Path: "/keys/rotate", Summary: "Rotate the key", Description: "Rotates the API key and answers it once.",
				Response: reflect.TypeFor[KeySecret](), ShownOnce: true, PersonActions: []string{httpwire.PersonKeyRotate},
				Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{SchemeSession}, PersonOnly: true, RecentAuth: true},
			},
		},
		Mounts: []httpwire.Mount{{
			Handler: http.NotFoundHandler(),
			Rows: []httpwire.Endpoint{{
				Name: "files.get", Method: http.MethodGet, Path: "/files/{name}", Summary: "Read a file", Description: "Reads a stored file.",
				Params: reflect.TypeFor[FileParams](), Kind: httpwire.Raw, ContentTypes: []string{"application/octet-stream"}, Access: session,
			}},
		}},
	}
}

// Unkeyed drops t's Keyed rows, leaving the table httpwire's first train-1
// tag starts: its New refuses a Keyed row. It drops the schemes only those
// rows named too, since the document declares only the schemes rows accept.
func Unkeyed(t *httpwire.Table) {
	t.Endpoints = slices.DeleteFunc(t.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Keyed })
	named := map[string]bool{}
	for _, ep := range t.Endpoints {
		for _, s := range ep.Access.Schemes {
			named[s] = true
		}
	}
	for _, m := range t.Mounts {
		for _, ep := range m.Rows {
			for _, s := range ep.Access.Schemes {
				named[s] = true
			}
		}
	}
	t.Schemes = slices.DeleteFunc(t.Schemes, func(s httpwire.Scheme) bool { return !named[s.Name] })
}
