// Package table holds a fixture httpwire table, one row per kind and
// feature, and the wire types its rows name.
package table

import (
	"net/http"
	"reflect"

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

var session = httpwire.Access{Class: httpwire.Session}

// Catalog is httpwire's catalog with the fixture's codes and its guard's.
func Catalog() *httpwire.Catalog {
	c := httpwire.NewCatalog()
	for code, s := range map[string]httpserver.CodeSpec{
		"note_missing":   {Status: http.StatusNotFound, Remediation: NoteMissingRemediation},
		"job_busy":       {Status: http.StatusConflict, Remediation: JobBusyRemediation, NoEffect: true},
		"auth_required":  {Status: http.StatusUnauthorized, Remediation: "Sign in, then retry."},
		"auth_forbidden": {Status: http.StatusForbidden, Remediation: "Use a key with the scope this needs."},
	} {
		if err := c.Add(code, s); err != nil {
			panic(err)
		}
	}
	return c
}

// GuardCodes is the fixture guard's codes for an Access.
func GuardCodes(a httpwire.Access) []string {
	switch a.Class {
	case httpwire.Session:
		return []string{"auth_required"}
	case httpwire.Key, httpwire.Scoped:
		return []string{"auth_required", "auth_forbidden"}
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
		Sources:      []httpwire.FeedSource{{Name: "store", Log: true}},
		Kinds:        []httpwire.FeedKind{{Name: "notes", Source: "store"}},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "notes.list", Method: http.MethodGet, Path: "/api/notes", Summary: "List notes", Description: "Lists the notes, a page at a time.",
				Query: reflect.TypeFor[NotesQuery](), Response: reflect.TypeFor[httpwire.List[Note]](), List: true, Access: session, Changes: []string{"notes"},
			},
			{
				Name: "notes.read", Method: http.MethodGet, Path: "/api/notes/{id}", Summary: "Read a note", Description: "Reads one note.",
				Params: reflect.TypeFor[NoteParams](), Response: reflect.TypeFor[Note](), Access: session, Codes: []string{"note_missing"},
			},
			{
				Name: "notes.save", Method: http.MethodPut, Path: "/api/notes/{id}", Summary: "Save a note", Description: "Saves a note read at its tag.",
				Params: reflect.TypeFor[NoteParams](), Request: reflect.TypeFor[NoteBody](), Response: reflect.TypeFor[Note](),
				Access: session, Codes: []string{"note_missing"}, IfMatch: true,
				Reasons: map[string]httpwire.ReasonSet{
					"note_missing": {Listed: []string{"deleted", "archived"}},
					"bad_body":     {Listed: []string{"text"}, Open: true},
				},
			},
			{
				Name: "notes.remove", Method: http.MethodDelete, Path: "/api/notes/{id}", Summary: "Remove a note", Description: "Removes a note.",
				Params: reflect.TypeFor[NoteParams](), Access: session,
			},
			{
				Name: "notes.recent", Method: http.MethodGet, Path: "/api/notes/recent", Summary: "Recent notes", Description: "Lists the latest notes, or none.",
				Response: reflect.TypeFor[[]Note](), Access: session, Successes: []httpwire.Success{{Status: http.StatusNoContent}}, Personal: true,
			},
			{
				Name: "jobs.start", Method: http.MethodPost, Path: "/api/jobs", Summary: "Start a job", Description: "Starts a job.",
				Request: reflect.TypeFor[JobStart](), Response: reflect.TypeFor[Job](), Status: http.StatusAccepted,
				Access: httpwire.Access{Class: httpwire.Scoped, Scope: "operate"}, Codes: []string{"job_busy"}, Keyed: true,
			},
			{
				Name: "users.register", Method: http.MethodPost, Path: "/api/users", Summary: "Register", Description: "Registers a user, or answers the one already registered.",
				Request: reflect.TypeFor[Registration](), Response: reflect.TypeFor[User](), Status: http.StatusCreated,
				Successes: []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[User]()}}, Access: httpwire.Access{Class: httpwire.Public},
			},
			{
				Name: "archive.export", Method: http.MethodGet, Path: "/api/archive", Summary: "Export", Description: "Exports an archive.",
				Kind: httpwire.Raw, ContentType: "application/zip", Access: session,
			},
			{
				Name: "auth.sso", Method: http.MethodGet, Path: "/api/auth/sso", Summary: "Sign in elsewhere", Description: "Redirects to the identity provider.",
				Kind: httpwire.Redirect, Status: http.StatusSeeOther, Access: httpwire.Access{Class: httpwire.Public},
			},
			{
				Name: "events.stream", Method: http.MethodGet, Path: "/api/events", Summary: "Events", Description: "Streams the note events.",
				Kind: httpwire.Stream, Access: session,
				Events: []httpwire.Event{
					{Name: "note_changed", Data: reflect.TypeFor[NoteChanged](), Readers: session},
					{Name: "job_done", Data: reflect.TypeFor[Job](), Readers: httpwire.Access{Class: httpwire.Key, Scope: "read"}},
					{Name: "heartbeat", Data: reflect.TypeFor[NoteChanged]()},
				},
			},
			{
				Name: "keys.rotate", Method: http.MethodPost, Path: "/api/keys/rotate", Summary: "Rotate the key", Description: "Rotates the API key and answers it once.",
				Response: reflect.TypeFor[KeySecret](), ShownOnce: true, PersonActions: []string{httpwire.PersonKeyRotate},
				Access: httpwire.Access{Class: httpwire.Session, PersonOnly: true, RecentAuth: true},
			},
		},
		Mounts: []httpwire.Mount{{
			Handler: http.NotFoundHandler(),
			Rows: []httpwire.Endpoint{{
				Name: "files.get", Method: http.MethodGet, Path: "/api/files/{name}", Summary: "Read a file", Description: "Reads a stored file.",
				Params: reflect.TypeFor[FileParams](), Kind: httpwire.Raw, ContentType: "application/octet-stream", Access: session,
			}},
		}},
	}
}
