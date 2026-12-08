// Package transport holds the httpwire table of @cplieger/httpwire's
// TRANSPORT_FIXTURE: its rows, as httpwire's Go suite declares them, and
// the wire types they name.
package transport

import (
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/httpwire"
)

// NoteID is a note's path value.
type NoteID string

// MaxBytes bounds a note id.
func (NoteID) MaxBytes() int { return 64 }

// NoteParams names a note's path wildcard.
type NoteParams struct {
	ID NoteID `json:"id"`
}

// FileID is a file's path value.
type FileID string

// MaxBytes bounds a file id.
func (FileID) MaxBytes() int { return 64 }

// FileParams names a file's path wildcard.
type FileParams struct {
	ID FileID `json:"id"`
}

// Hint is a session change's body: the account to sign in as, empty to
// sign out.
type Hint struct {
	Hint string `json:"hint"`
}

// Note is a note as a read answers it, with the tag a save sends back.
type Note struct {
	ID   string       `json:"id"`
	Text string       `json:"text"`
	Tag  httpwire.Tag `json:"tag"`
}

// NoteBody is a note save's body.
type NoteBody struct {
	Text string `json:"text"`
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

// Nudge is a held wait's answer.
type Nudge struct {
	Kind string `json:"kind"`
}

// Table answers a fresh, underived table of the fixture's rows.
func Table() *httpwire.Table {
	public := httpwire.Access{Class: httpwire.Public}
	return &httpwire.Table{
		Catalog: httpwire.NewCatalog(),
		Prefix:  "/api",
		Schemes: []httpwire.Scheme{
			{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "transport_session"},
			{Name: "key", Kind: httpwire.SchemeBearer},
		},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "notes.read", Method: http.MethodGet, Path: "/notes/{id}", Summary: "Read a note", Description: "Reads one note.",
				Params: reflect.TypeFor[NoteParams](), Response: reflect.TypeFor[Note](), Access: httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}},
			},
			{
				Name: "notes.save", Method: http.MethodPut, Path: "/notes/{id}", Summary: "Save a note", Description: "Saves a note read at its tag.",
				Params: reflect.TypeFor[NoteParams](), Request: reflect.TypeFor[NoteBody](), Response: reflect.TypeFor[Note](),
				Access: public, IfMatch: true,
			},
			{
				Name: "users.register", Method: http.MethodPost, Path: "/users", Summary: "Register", Description: "Registers a user, or answers the one a resend registered.",
				Request: reflect.TypeFor[Registration](), Response: reflect.TypeFor[User](), Status: http.StatusCreated,
				Successes: []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[User]()}},
				Access:    httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}, Keyed: true, Window: 90 * time.Second,
			},
			{
				Name: "events.wait", Method: http.MethodGet, Path: "/events/wait", Summary: "Wait", Description: "Waits for a change, or answers none.",
				Response: reflect.TypeFor[Nudge](), Successes: []httpwire.Success{{Status: http.StatusNoContent}}, Access: public, Held: true,
			},
			{
				Name: "session.change", Method: http.MethodPost, Path: "/session", Summary: "Change the session", Description: "Signs in or out as the named account.",
				Request: reflect.TypeFor[Hint](), Kind: httpwire.Raw, ContentTypes: []string{"application/json"}, Access: public, SetsCredential: true,
			},
			{
				Name: "files.read", Method: http.MethodGet, Path: "/files/{id}", Summary: "Read a file", Description: "Reads a file.",
				Params: reflect.TypeFor[FileParams](), Kind: httpwire.Raw, ContentTypes: []string{"text/plain"}, Access: public, Conditional: true,
			},
		},
	}
}
