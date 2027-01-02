// Package table holds a fixture httpwire table, one row per kind and
// access class, and the wire types its rows and the tests' own rows name.
package table

import (
	"net/http"
	"reflect"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// NoteID is a note's path value.
type NoteID string

// Bytes bounds a note id.
func (NoteID) Bytes() (lo, hi int) { return 0, 64 }

// FileName is a mounted file's path value.
type FileName string

// Bytes bounds a file name.
func (FileName) Bytes() (lo, hi int) { return 0, 255 }

// NoteParams names a note's path wildcard.
type NoteParams struct {
	ID NoteID `json:"id"`
}

// FileParams names a stored file by its path segment.
type FileParams struct {
	Name FileName `json:"name"`
}

// Label is one label a note list filters by.
type Label string

// Bytes bounds a label.
func (Label) Bytes() (lo, hi int) { return 0, 32 }

// Labels is a note list's label filter, sent once per label.
type Labels []Label

// Count bounds the labels one list names.
func (Labels) Count() (lo, hi int) { return 1, 8 }

// NoteSort is an order of the note list.
type NoteSort string

// Values are the orders, the newest note first without one.
func (NoteSort) Values() []string { return httpwire.Orders("-added", "text", httpwire.BestMatch) }

// Bytes bounds an order.
func (NoteSort) Bytes() (lo, hi int) { return 1, 16 }

// NotesQuery is the note list's query: a page, a label filter, a search and an
// order.
type NotesQuery struct {
	Labels Labels          `json:"label,omitempty"`
	Q      httpwire.Search `json:"q,omitempty"`
	Sort   NoteSort        `json:"sort,omitempty"`
	httpwire.Page
}

// Actor names the person a request acts for.
type Actor string

// Bytes bounds an actor's name.
func (Actor) Bytes() (lo, hi int) { return 0, 64 }

// AuditHeaders are the request headers a note's audit reads: a required one
// and an optional one.
type AuditHeaders struct {
	As    Actor `header:"Fixture-As"`
	Trace bool  `header:"fixture-trace,omitempty"`
}

// SortColumn is the column a sorted list orders by.
type SortColumn int32

func (SortColumn) Range() (lo, hi int64) { return 0, 7 }

// SpelledQuery is a query whose wire names spell no TS identifier.
type SpelledQuery struct {
	SortBy     SortColumn `json:"sort-by,omitempty"`
	IncludeOld bool       `json:"include-old,omitempty"`
}

// CountedNotes is a note list with the numbers behind its filters.
type CountedNotes struct {
	httpwire.List[Note]
	httpwire.Counted
}

// CountedQuery asks for them.
type CountedQuery struct {
	httpwire.Page
	httpwire.AskCounts
}

// Note is a note as a read answers it, with the tag a save names.
type Note struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	Tag  string `json:"tag"`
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

// Link is a connection to another service, with the secrets it needs.
type Link struct {
	Address  Label                       `json:"address"`
	Password httpwire.Null[LinkPassword] `json:"password"`
	Token    httpwire.Secret             `json:"token,omitzero"`
}

// LinkPassword is a secret with a limit of its own.
type LinkPassword struct{ httpwire.Secret }

// Bytes bounds a password.
func (LinkPassword) Bytes() (lo, hi int) { return 0, 40 }

// DoorTicket is an answer only a row its adapter admits gives, so no fixture
// row names it.
type DoorTicket struct {
	Seat DoorSeat `json:"seat"`
	Row  DoorRow  `json:"row"`
}

// DoorSeat is a part of DoorTicket, a type of its own in each output.
type DoorSeat struct {
	Number SortColumn `json:"number"`
}

// DoorPlan holds DoorRow and is reached by no row.
type DoorPlan struct {
	Rows []DoorRow `json:"rows"`
}

// DoorRow is an enum of DoorTicket and DoorPlan alone.
type DoorRow string

// Values lists the rows.
func (DoorRow) Values() []string { return []string{"front", "back"} }

// NoteChanged is the stream's event data.
type NoteChanged struct {
	ID string `json:"id"`
}

// ArrFailure is arr_failure's detail: the media server that refused and
// how.
type ArrFailure struct {
	App       string `json:"app"`
	Status    int32  `json:"status,omitzero"`
	Transient bool   `json:"transient"`
}

// Remediations of the fixture's own codes.
const (
	NoteMissingRemediation = "Read the note list again; this note is gone."
	KindUnknownRemediation = "Choose a kind that the list of jobs has."
	JobRunningRemediation  = "Wait for the running job to end, then start again."
	ArrFailureRemediation  = "Check the media server the detail names, then retry."
)

// The fixture's schemes: a session cookie and an API key as a bearer token.
const (
	SchemeSession = "session"
	SchemeKey     = "key"
)

var session = httpwire.Access{Class: httpwire.Session, Schemes: []string{SchemeSession}}

// Catalog is httpwire's catalog with the fixture's codes, its guard's and
// each of extra's.
func Catalog(extra ...map[errcode.Code]httpwire.Spec) *httpwire.Catalog {
	// New refuses a guard code the catalog does not flag PreLookup: the
	// guard answers it before a Keyed row's slot is read.
	c, err := httpwire.NewCatalog(append([]map[errcode.Code]httpwire.Spec{{
		"note_missing":   {Status: http.StatusNotFound, Remediation: NoteMissingRemediation},
		"job_running":    {Status: http.StatusConflict, Remediation: JobRunningRemediation, NoEffect: true},
		"auth_required":  {Status: http.StatusUnauthorized, Remediation: "Sign in, then retry.", NoEffect: true, PreLookup: true},
		"auth_forbidden": {Status: http.StatusForbidden, Remediation: "Use a key with the scope this needs.", NoEffect: true, PreLookup: true},
		"kind_unknown":   {Finding: true, Remediation: KindUnknownRemediation},
		"arr_failure":    {Status: http.StatusBadGateway, Remediation: ArrFailureRemediation, NoEffect: true, Detail: reflect.TypeFor[ArrFailure]()},
	}}, extra...)...)
	if err != nil {
		panic(err)
	}
	return c
}

// GuardCodes is the fixture guard's codes for an Access.
func GuardCodes(a httpwire.Access) []errcode.Code {
	switch a.Class {
	case httpwire.Session:
		return []errcode.Code{"auth_required"}
	case httpwire.Key, httpwire.Scoped:
		return []errcode.Code{"auth_required", "auth_forbidden"}
	}
	return nil
}

// Table answers a fresh, underived fixture table.
func Table() *httpwire.Table {
	return &httpwire.Table{
		Catalog:       Catalog(),
		Prefix:        "/api",
		ClientVersion: true,
		Schemes: []httpwire.Scheme{
			{Name: SchemeSession, Kind: httpwire.SchemeAPIKeyCookie, Param: "fixture_session"},
			{Name: SchemeKey, Kind: httpwire.SchemeBearer},
		},
		Lists: session,
		Areas: []httpwire.Area{
			{Name: "auth", Description: "Signing in through the identity provider."},
			{Name: "covers", Description: "The notes' cover images."},
			{Name: "events", Description: "The note and job events."},
			{Name: "files", Description: "Stored files and their bytes."},
			{Name: "jobs", Description: "Background jobs."},
			{Name: "notes", Description: "Notes, each read by its id."},
			{Name: "users", Description: "The users who sign in."},
		},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "notes.get", Method: http.MethodGet, Path: "/notes/{id}", Summary: "Read a note", Description: "Reads one note.",
				Params: reflect.TypeFor[NoteParams](), Response: reflect.TypeFor[Note](), Access: session, Codes: []errcode.Code{"note_missing"}, Changes: []string{"notes"},
			},
			{
				Name: "jobs.start", Method: http.MethodPost, Path: "/jobs", Summary: "Start a job", Description: "Starts a job.",
				Request: reflect.TypeFor[JobStart](), Response: reflect.TypeFor[Job](), Status: http.StatusAccepted,
				Access: httpwire.Access{Class: httpwire.Scoped, Scope: "operate", Schemes: []string{SchemeKey}}, Codes: []errcode.Code{"job_running", "kind_unknown", "arr_failure"}, Keyed: true,
			},
			{
				Name: "users.register", Method: http.MethodPost, Path: "/users/register", Summary: "Register", Description: "Registers a user, or answers the one already registered.",
				Request: reflect.TypeFor[Registration](), Response: reflect.TypeFor[User](), Status: http.StatusCreated,
				Successes: []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[User]()}}, Access: httpwire.Access{Class: httpwire.Public},
			},
			{
				Name: "covers.get", Method: http.MethodGet, Path: "/covers/{id}", Summary: "Read a cover", Description: "Reads a note's cover image, or answers that the held one is current.",
				Params: reflect.TypeFor[NoteParams](), Kind: httpwire.Raw, ContentTypes: []string{"image/jpeg", "image/png"}, Conditional: true, Access: httpwire.Access{Class: httpwire.Public},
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
				Name: "files.get", Method: http.MethodGet, Path: "/files/{name}", Summary: "Read a file", Description: "Reads a stored file.",
				Params: reflect.TypeFor[FileParams](), Kind: httpwire.Raw, ContentTypes: []string{"application/octet-stream"}, Access: httpwire.Access{Class: httpwire.Key, Schemes: []string{SchemeKey}},
			},
		},
	}
}
