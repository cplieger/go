// Package transport holds the httpwire table of @cplieger/httpwire's
// TRANSPORT_FIXTURE: its rows, as httpwire's Go suite declares them, and
// the wire types they name.
package transport

import (
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// NoteID is a note's path value.
type NoteID string

// Bytes bounds a note id.
func (NoteID) Bytes() (lo, hi int) { return 0, 64 }

// NoteParams names a note's path wildcard.
type NoteParams struct {
	ID NoteID `json:"id"`
}

// FileID is a file's path value.
type FileID string

// Bytes bounds a file id.
func (FileID) Bytes() (lo, hi int) { return 0, 64 }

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
	ID   string `json:"id"`
	Text string `json:"text"`
	Tag  string `json:"tag"`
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

// ErrClosed is the note store's could-not-begin error, which its owner maps
// to store_unavailable.
var ErrClosed = errors.New("store closed")

// ErrCommitUnknown is the note store's error when a commit's outcome is
// unknown, which an unkeyed write answers as outcome_unknown.
var ErrCommitUnknown = errors.New("commit outcome unknown")

// store and commits are the note store's owners, as httpwire's twin of
// this table declares them.
var (
	store = &httpwire.Owner{
		Name: "notes", Sentinels: map[string]error{"ErrClosed": ErrClosed},
		Codes: []httpwire.OwnerCode{{Err: ErrClosed, Code: "store_unavailable"}},
	}
	commits = &httpwire.Owner{
		Name: "notes", Sentinels: map[string]error{"ErrCommitUnknown": ErrCommitUnknown},
		Codes: []httpwire.OwnerCode{{Err: ErrCommitUnknown, Code: "outcome_unknown"}},
	}
)

// Table answers a fresh, underived table of the fixture's rows.
func Table() *httpwire.Table {
	public := httpwire.Access{Class: httpwire.Public}
	scoped := func(scope string) httpwire.Access {
		return httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: scope}
	}
	return &httpwire.Table{
		Version: httpwire.APIVersion{Major: 3, Minor: 4}, // the fixture's wireVersion
		Catalog: catalog(),
		Prefix:  "/api",
		Schemes: []httpwire.Scheme{
			{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "transport_session"},
			{Name: "key", Kind: httpwire.SchemeBearer},
		},
		Areas: []httpwire.Area{
			{Name: "events", Description: "Waiting for a change."},
			{Name: "files", Description: "Stored files and their bytes."},
			{Name: "notes", Description: "Notes, each read by its id."},
			{Name: "session", Description: "The signed-in session."},
			{Name: "users", Description: "The users who sign in."},
		},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "notes.get", Method: http.MethodGet, Path: "/notes/{id}", Summary: "Read a note", Description: "Reads one note.",
				Params: reflect.TypeFor[NoteParams](), Response: reflect.TypeFor[Note](), Access: scoped("read"),
				Owners: []*httpwire.Owner{store},
			},
			{
				Name: "notes.save", Method: http.MethodPut, Path: "/notes/{id}", Summary: "Save a note", Description: "Saves a note read at its tag.",
				Params: reflect.TypeFor[NoteParams](), Request: reflect.TypeFor[NoteBody](), Response: reflect.TypeFor[Note](),
				Access: scoped("write"), IfMatch: true, Owners: []*httpwire.Owner{commits, store},
			},
			{
				Name: "users.register", Method: http.MethodPost, Path: "/users/register", Summary: "Register", Description: "Registers a user, or answers the one a resend registered.",
				Request: reflect.TypeFor[Registration](), Response: reflect.TypeFor[User](), Status: http.StatusCreated,
				Successes: []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[User]()}},
				Access:    httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"key"}, Scope: "write"}, Keyed: true, Window: 90 * time.Second,
			},
			{
				Name: "events.wait", Method: http.MethodGet, Path: "/events/wait", Summary: "Wait", Description: "Waits for a change, or answers none.",
				Response: reflect.TypeFor[Nudge](), Successes: []httpwire.Success{{Status: http.StatusNoContent}}, Access: public, Held: true,
			},
			{
				Name: "session.change", Method: http.MethodPost, Path: "/session/change", Summary: "Change the session", Description: "Signs in or out as the named account.",
				Request: reflect.TypeFor[Hint](), Kind: httpwire.Raw, ContentTypes: []string{"application/json"}, Access: public, SetsCredential: true, Codes: []errcode.Code{"attempts_spent"},
			},
			{
				Name: "files.get", Method: http.MethodGet, Path: "/files/{id}", Summary: "Read a file", Description: "Reads a file.",
				Params: reflect.TypeFor[FileParams](), Kind: httpwire.Raw, ContentTypes: []string{"text/plain"}, Access: public, Conditional: true,
			},
		},
	}
}

// GuardCodes is the fixture guard's codes: none, so each row's union holds
// only the codes TRANSPORT_FIXTURE lists for it.
func GuardCodes(httpwire.Access) []errcode.Code { return nil }

// catalog is httpwire's built-in catalog with the fixture's own code.
func catalog() *httpwire.Catalog {
	c, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{
		"attempts_spent": {Status: http.StatusForbidden, PreLookup: true, Remediation: "Wait a day, then sign in again."},
	})
	if err != nil {
		panic(err)
	}
	return c
}
