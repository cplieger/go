package httpwire_test

import (
	"cmp"
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// TestReservedVerbShapes holds each reserved verb to its row shape and
// every other verb to a GET or a POST (app-api-layer.md 1.1; owner 8 Dec,
// fleet cross-review 8792; a create row's only success, owner 10 Dec; the
// stream verb, owner 9 Dec).
func TestReservedVerbShapes(t *testing.T) {
	jsonGet := httpwire.Endpoint{Method: http.MethodGet, Response: reflect.TypeFor[job]()}
	post := httpwire.Endpoint{Method: http.MethodPost, Request: reflect.TypeFor[startRequest](), Response: reflect.TypeFor[job]()}
	with := func(ep httpwire.Endpoint, f func(*httpwire.Endpoint)) httpwire.Endpoint { f(&ep); return ep }
	listRow := httpwire.Endpoint{
		Method: http.MethodGet, Query: reflect.TypeFor[entryQuery](), Response: reflect.TypeFor[httpwire.List[entry]](), List: true,
	}
	created := with(post, func(e *httpwire.Endpoint) { e.Status = http.StatusCreated })
	started := with(post, func(e *httpwire.Endpoint) {
		e.Status, e.Response, e.Codes = http.StatusAccepted, nil, []errcode.Code{"job_running"}
	})
	saved := httpwire.Endpoint{Method: http.MethodPut, Request: reflect.TypeFor[otherBody](), IfMatch: true}
	stream := httpwire.Endpoint{Method: http.MethodGet, Kind: httpwire.Stream, Events: []httpwire.Event{{Name: "changed", Data: reflect.TypeFor[changed]()}}}
	cases := map[string]struct {
		verb string
		ep   httpwire.Endpoint
		want string // "" accepts
	}{
		"list on a List row":                       {"list", listRow, ""},
		"list on a GET that is not List":           {"list", jsonGet, `verb "list" is reserved for a GET row with List set`},
		"get on a JSON GET":                        {"get", jsonGet, ""},
		"get on a Raw GET":                         {"get", httpwire.Endpoint{Method: http.MethodGet, Kind: httpwire.Raw, ContentTypes: []string{"text/csv"}}, ""},
		"get on a List row":                        {"get", listRow, `verb "get" is reserved for a JSON or Raw GET row that answers one resource, neither a List nor a JSON array`},
		"get answering a slice":                    {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[[]job]() }), `verb "get" is reserved for a JSON or Raw GET row that answers one resource, neither a List nor a JSON array`},
		"get answering a named slice":              {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[jobList]() }), `verb "get" is reserved`},
		"get answering an array":                   {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[[2]job]() }), `verb "get" is reserved`},
		"get answering bytes":                      {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[[]byte]() }), ""},
		"get answering a slice with MarshalText":   {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[jobTags]() }), ""},
		"get answering a pointer to such a slice":  {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[*jobTags]() }), ""},
		"get answering a pointer to a slice":       {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[*[]job]() }), `verb "get" is reserved`},
		"get answering a pointer to an array":      {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[*[2]job]() }), `verb "get" is reserved`},
		"get answering a Null slice":               {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[httpwire.Null[[]job]]() }), `verb "get" is reserved`},
		"get answering Null bytes":                 {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[httpwire.Null[[]byte]]() }), ""},
		"get answering bytes with MarshalText":     {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[[]octet]() }), `verb "get" is reserved`},
		"get answering a pointer to a Null slice":  {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[*httpwire.Null[[]job]]() }), `verb "get" is reserved`},
		"get answering a Null of a Null slice":     {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[httpwire.Null[*httpwire.Null[[]job]]]() }), `verb "get" is reserved`},
		"get answering a named pointer to a slice": {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[jobsRef]() }), `verb "get" is reserved`},
		"get answering a Null slice beside an embedded pointer": {"get", with(jsonGet, func(e *httpwire.Endpoint) {
			e.Response = reflect.TypeFor[struct {
				httpwire.Null[[]job]
				*otherBody
			}]()
		}), `verb "get" is reserved`},
		"get answering a named byte slice":       {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[blob]() }), ""},
		"get answering a slice with MarshalJSON": {"get", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[jobRows]() }), ""},
		"get answering a struct that embeds a Null slice": {"get", with(jsonGet, func(e *httpwire.Endpoint) {
			e.Response = reflect.TypeFor[struct{ httpwire.Null[[]job] }]()
		}), `verb "get" is reserved`},
		"get answering a struct that embeds a Null slice and writes itself": {"get", with(jsonGet, func(e *httpwire.Endpoint) {
			e.Response = reflect.TypeFor[jobsDigest]()
		}), ""},
		"get with a slice in an extra success": {"get", with(jsonGet, func(e *httpwire.Endpoint) {
			e.Response, e.Status = nil, http.StatusNoContent
			e.Successes = []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[[]job]()}}
		}), `verb "get" is reserved`},
		"a custom verb answering a slice": {"all", with(jsonGet, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[[]job]() }), ""},
		"get on a POST":                   {"get", post, `verb "get" is reserved`},
		"get on a Stream row":             {"get", stream, `verb "get" is reserved`},
		"create answering 201":            {"create", created, ""},
		"create answering 200":            {"create", post, `verb "create" is reserved for a JSON POST row whose one success is 201`},
		"create with another success": {"create", with(created, func(e *httpwire.Endpoint) {
			e.Successes = []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[job]()}}
		}), `verb "create" is reserved`},
		"create on a PUT":                                  {"create", with(created, func(e *httpwire.Endpoint) { e.Method = http.MethodPut }), `verb "create" is reserved`},
		"save on a PUT under IfMatch":                      {"save", saved, ""},
		"save on a PUT with no IfMatch":                    {"save", with(saved, func(e *httpwire.Endpoint) { e.IfMatch = false }), `verb "save" is reserved for a PUT row under If-Match`},
		"save on a PATCH":                                  {"save", with(saved, func(e *httpwire.Endpoint) { e.Method = http.MethodPatch }), `verb "save" is reserved`},
		"delete on a DELETE":                               {"delete", httpwire.Endpoint{Method: http.MethodDelete}, ""},
		"delete on a POST":                                 {"delete", httpwire.Endpoint{Method: http.MethodPost}, `verb "delete" is reserved for a DELETE row with no Request or RequestTypes`},
		"delete with a Request":                            {"delete", httpwire.Endpoint{Method: http.MethodDelete, Request: reflect.TypeFor[otherBody]()}, `verb "delete" is reserved for a DELETE row with no Request or RequestTypes`},
		"delete with RequestTypes":                         {"delete", httpwire.Endpoint{Method: http.MethodDelete, RequestTypes: []string{"application/octet-stream"}}, `verb "delete" is reserved for a DELETE row with no Request or RequestTypes`},
		"start answering 202 with job_running":             {"start", started, ""},
		"start answering 200":                              {"start", with(started, func(e *httpwire.Endpoint) { e.Status, e.Response = 0, reflect.TypeFor[job]() }), `verb "start" is reserved for a POST row answering 202, with 409 job_running in its union`},
		"start with no job_running":                        {"start", with(started, func(e *httpwire.Endpoint) { e.Codes = nil }), `verb "start" is reserved`},
		"cancel on a POST":                                 {"cancel", httpwire.Endpoint{Method: http.MethodPost}, ""},
		"cancel on a DELETE":                               {"cancel", httpwire.Endpoint{Method: http.MethodDelete}, `verb "cancel" is reserved for a POST row`},
		"stream on a Stream row":                           {"stream", stream, ""},
		"stream on a JSON GET":                             {"stream", jsonGet, `verb "stream" is reserved for a GET row of kind Stream`},
		"a custom verb on a GET":                           {"history", jsonGet, ""},
		"a custom verb on a POST":                          {"stop_now", httpwire.Endpoint{Method: http.MethodPost}, ""},
		"a custom verb on a PUT":                           {"rename", with(saved, func(e *httpwire.Endpoint) { e.IfMatch = false }), `verb "rename" is a custom method, a GET or a POST row, never PUT`},
		"a custom verb on a DELETE":                        {"purge", httpwire.Endpoint{Method: http.MethodDelete}, `verb "purge" is a custom method, a GET or a POST row, never DELETE`},
		"a custom verb whose path ends in another segment": {"history", jsonGet, `Path segment 1 is not "history": a custom method's path ends in its verb`},
		"a custom verb whose path keeps its _":             {"stop_now", httpwire.Endpoint{Method: http.MethodPost}, `Path segment 2 is not "stop-now": a custom method's path ends in its verb`},
		"a custom verb whose path encodes its -":           {"stop_now", httpwire.Endpoint{Method: http.MethodPost}, ""},
	}
	// A custom method's path ends in its verb (1.1); the reserved verbs keep
	// /items.
	paths := map[string]string{
		"a custom verb on a GET":               "/items/history",
		"a custom verb answering a slice":      "/items/all",
		"a custom verb on a POST":              "/items/stop-now",
		"a custom verb on a PUT":               "/items/rename",
		"a custom verb on a DELETE":            "/items/purge",
		"a custom verb whose path keeps its _": "/items/stop_now",
		// The router matches a segment once unescaped, so %2D is the verb's -.
		"a custom verb whose path encodes its -": "/items/stop%2Dnow",
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ep := c.ep
			ep.Name, ep.Path, ep.Summary, ep.Description, ep.Access = "items."+c.verb, cmp.Or(paths[name], "/items"), "Go", "Does it.", public
			tb := &httpwire.Table{Catalog: runningCatalog(t, http.StatusConflict), Endpoints: []httpwire.Endpoint{ep}}
			_, err := httpwire.Derive(described(tb), guardCodes)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("Derive refused the row: %v", err)
			case c.want != "" && err == nil:
				t.Fatal("Derive accepted the row")
			case c.want != "" && !strings.Contains(err.Error(), `row "items.`+c.verb+`": `+c.want):
				t.Errorf("error %q does not hold %q", err, c.want)
			}
		})
	}
}

type jobList []job

// octet is a byte with its own text form, so a slice of it is a JSON
// array of strings rather than base64.
type octet uint8

func (octet) MarshalText() ([]byte, error) { return []byte("o"), nil }

// jobTags is a slice that writes itself as one JSON string.
type jobTags []string

func (jobTags) MarshalText() ([]byte, error) { return []byte("tags"), nil }

// jobsRef is a named pointer, which encoding/json writes as its slice.
type jobsRef *[]job

// nullLink is a pointer to a Null of itself, whose every value writes
// null.
type nullLink *httpwire.Null[nullLink]

// blob is a named slice of a named byte with no text form, a base64
// string.
type (
	blobByte uint8
	blob     []blobByte
)

// jobRows is a slice that writes itself as one JSON object.
type jobRows []job

func (jobRows) MarshalJSON() ([]byte, error) { return []byte(`{"rows":0}`), nil }

// jobsDigest embeds a Null of a slice and writes itself as one object.
type jobsDigest struct {
	httpwire.Null[[]job]
}

func (jobsDigest) MarshalJSON() ([]byte, error) { return []byte(`{"digest":"d"}`), nil }

// A get answering a pointer to a Null of itself ends: Derive takes it, and
// within a second, since no value of the type ends in an array.
func TestAGetAnsweringARecursiveNullEnds(t *testing.T) {
	tb := &httpwire.Table{Catalog: fixtureCatalog(t), Endpoints: []httpwire.Endpoint{{
		Name: "items.get", Method: http.MethodGet, Path: "/items", Summary: "Go", Description: "Does it.", Access: public,
		Response: reflect.TypeFor[nullLink](),
	}}}
	done := make(chan error, 1)
	go func() {
		_, err := httpwire.Derive(described(tb), guardCodes)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Derive refused the row: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Derive did not end within a second")
	}
}

// jobsNilDigest embeds a pointer to a Null that a value leaves nil, and
// writes itself as one object.
type jobsNilDigest struct {
	*httpwire.Null[[]job]
}

func (jobsNilDigest) MarshalJSON() ([]byte, error) { return []byte(`{"digest":"nil"}`), nil }

// A type that embeds a Null is written by its own JSON method, not as the
// Null's V, and a nil embedded pointer is never called through.
func TestATypeEmbeddingANullWritesItself(t *testing.T) {
	c := newCase(t)
	c.tb.Endpoints = append(c.tb.Endpoints, httpwire.Endpoint{
		Name: "notes.nil_digest", Method: http.MethodGet, Path: "/notes/nil-digest", Summary: "Read the digest", Description: "Reads the digest.",
		Response: reflect.TypeFor[jobsNilDigest](), Access: public,
	})
	c.extra = append(c.extra, httpwire.Bind("notes.nil_digest", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (jobsNilDigest, error) {
		return jobsNilDigest{}, nil
	}))
	c.tb.Endpoints = append(c.tb.Endpoints, httpwire.Endpoint{
		Name: "notes.digest", Method: http.MethodGet, Path: "/notes/digest", Summary: "Read the digest", Description: "Reads the digest.",
		Response: reflect.TypeFor[jobsDigest](), Access: public,
	})
	c.extra = append(c.extra, httpwire.Bind("notes.digest", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (jobsDigest, error) {
		return jobsDigest{httpwire.Null[[]job]{V: []job{{ID: "j1"}}, Valid: true}}, nil
	}))
	api := c.mustBuild(t)
	for path, want := range map[string]string{"/api/notes/digest": "{\"digest\":\"d\"}\n", "/api/notes/nil-digest": "{\"digest\":\"nil\"}\n"} {
		if rec := answer(api, request(http.MethodGet, path, "")); rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("%s answered %d %q, want 200 %q", path, rec.Code, rec.Body, want)
		}
	}
}

// statusWrap embeds a pointer to a Status that a value leaves nil.
type statusWrap struct {
	*httpwire.Status[jobAnswer]
}

// KeepAnswer reads a type that only embeds a Status as a plain answer,
// calling none of the Status's methods through the nil pointer.
func TestKeepAnswerReadsAnEmbeddedStatusAsABody(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	var ans httpwire.KeptAnswer
	kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		ans, _, _ = httpwire.KeepAnswer(ctx, statusWrap{}, nil)
		return jobAnswer{}, nil
	}
	kf.noCommit = true
	kf.quickJob(testKey("sw"))
	if ans.Status != http.StatusOK || ans.Code != "" {
		t.Errorf("KeepAnswer kept %d %q, want the plain 200 answer", ans.Status, ans.Code)
	}
}

// TestAStartRowsJobRunningIs409 holds a start row's job_running to 409
// (app-api-layer.md 1.1).
func TestAStartRowsJobRunningIs409(t *testing.T) {
	tb := &httpwire.Table{Catalog: runningCatalog(t, http.StatusUnprocessableEntity), Endpoints: []httpwire.Endpoint{{
		Name: "items.start", Method: http.MethodPost, Path: "/items", Summary: "Go", Description: "Does it.", Access: public,
		Request: reflect.TypeFor[startRequest](), Status: http.StatusAccepted, Codes: []errcode.Code{"job_running"},
	}}}
	_, err := httpwire.Derive(tb, guardCodes)
	if want := `row "items.start": verb "start" is reserved for a POST row answering 202, with 409 job_running in its union`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Derive = %v, want %q", err, want)
	}
}

// runningCatalog holds the fixture's codes with job_running at status.
func runningCatalog(t *testing.T, status int) *httpwire.Catalog {
	t.Helper()
	specs := fixtureSpecs()
	specs["job_running"] = httpwire.Spec{Status: status, Remediation: "Wait for the job to end."}
	return newCatalog(t, specs)
}

// TestACreateRowAnswersLocation holds a create row to its 201 with a
// Location (app-api-layer.md 1.1): its binding answers httpwire.Status[T],
// and a 201 with no Location is answered internal_error.
func TestACreateRowAnswersLocation(t *testing.T) {
	createRow := httpwire.Endpoint{
		Name: "notes.create", Method: http.MethodPost, Path: "/notes", Summary: "Create a note", Description: "Creates a note.",
		Request: reflect.TypeFor[startRequest](), Response: reflect.TypeFor[job](), Status: http.StatusCreated, Access: public,
	}
	cases := map[string]struct {
		bind     httpwire.Binding
		buildErr string
		status   int
		location string
	}{
		"with a Location": {bind: httpwire.Bind("notes.create", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (httpwire.Status[job], error) {
			return httpwire.Status[job]{Body: job{ID: "n1"}, Location: "/api/notes/n1"}, nil
		}), status: http.StatusCreated, location: "/api/notes/n1"},
		"with no Location": {bind: httpwire.Bind("notes.create", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (httpwire.Status[job], error) {
			return httpwire.Status[job]{Body: job{ID: "n1"}}, nil
		}), status: http.StatusInternalServerError},
		"a binding that cannot set one": {bind: httpwire.Bind("notes.create", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (job, error) {
			return job{ID: "n1"}, nil
		}), buildErr: `row "notes.create": a create row answers 201 with a Location, so the binding's R is httpwire.Status[T]`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			c.tb.Endpoints = append(c.tb.Endpoints, createRow)
			c.extra = append(c.extra, tc.bind)
			api, err := c.build()
			if tc.buildErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.buildErr) {
					t.Fatalf("New error %v does not hold %q", err, tc.buildErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			rec := answer(api, request(http.MethodPost, "/api/notes", `{"kind":"x"}`))
			if rec.Code != tc.status || rec.Header().Get("Location") != tc.location {
				t.Errorf("answer %d with Location %q, want %d with %q", rec.Code, rec.Header().Get("Location"), tc.status, tc.location)
			}
			if tc.status == http.StatusInternalServerError && codeOf(t, rec) != "internal_error" {
				t.Errorf("code %q, want internal_error", codeOf(t, rec))
			}
		})
	}
}
