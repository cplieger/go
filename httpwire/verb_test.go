package httpwire_test

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"net"
	"net/http"
	"reflect"
	"slices"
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

// nullLink is a pointer to a Null of itself, with no JSON object or array
// on its way back to itself.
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

// pp is a pointer to itself.
type pp *pp

// ppBody holds a pointer to itself as a member.
type ppBody struct {
	P pp `json:"p"`
}

// selfNull reads and writes as the Null it embeds by value, a Null of a
// pointer to itself; the pointer embedded beside it adds no JSON method.
type selfNull struct {
	httpwire.Null[*selfNull]
	*otherBody
}

// loopUnion is a request union whose one case reads its own JSON but
// holds a member that is a pointer to a Null of itself, which the binder's
// walk reads as a member of the case.
type loopUnion struct {
	Kind string          `json:"kind"`
	P    json.RawMessage `json:"p,omitempty"`
}

func (loopUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[loopCase]()}
}

type loopCase struct {
	P nullLink `json:"p,omitempty"`
}

func (*loopCase) UnmarshalJSON([]byte) error { return nil }

// chain reaches itself through a JSON member.
type chain struct {
	Next *chain `json:"next"`
}

// deriveWithin answers Derive's error for a table of ep alone, failing t
// when Derive does not end within a second.
func deriveWithin(t *testing.T, ep httpwire.Endpoint) error {
	t.Helper()
	ep.Summary, ep.Description, ep.Access = "Go", "Does it.", public
	tb := &httpwire.Table{Catalog: fixtureCatalog(t), Endpoints: []httpwire.Endpoint{ep}}
	done := make(chan error, 1)
	go func() {
		_, err := httpwire.Derive(described(tb), guardCodes)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		t.Fatal("Derive did not end within a second")
		return nil
	}
}

// Derive refuses, on the side a row carries it, a type whose pointers and
// Nulls enter a cycle with no JSON object or array between, which the
// binder's walks would follow without end, and takes a type that reaches
// itself through a member.
func TestDeriveRefusesTransparentCycles(t *testing.T) {
	const cycle = "enters a cycle through pointers and httpwire.Null alone"
	send := httpwire.Endpoint{Name: "items.send", Method: http.MethodPost, Path: "/items/send"}
	get := httpwire.Endpoint{Name: "items.get", Method: http.MethodGet, Path: "/items"}
	with := func(ep httpwire.Endpoint, f func(*httpwire.Endpoint)) httpwire.Endpoint { f(&ep); return ep }
	for name, tc := range map[string]struct {
		ep   httpwire.Endpoint
		want string // "" accepts
	}{
		"a request member pointing to itself":             {with(send, func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[ppBody]() }), "type httpwire_test.pp " + cycle},
		"a get answering a pointer to a Null of itself":   {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[nullLink]() }), cycle},
		"a request read as a Null of itself":              {with(send, func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[selfNull]() }), "type httpwire_test.selfNull " + cycle},
		"a union case's member that leads back to itself": {with(send, func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[loopUnion]() }), cycle + " on the read side"},
		"an answer reaching itself through a JSON member": {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[chain]() }), ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := deriveWithin(t, tc.ep)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("Derive refused the row: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("Derive answered %v, want an error holding %q", err, tc.want)
			}
		})
	}
}

// cycleDetail is a detail type holding a pointer to itself.
type cycleDetail struct {
	P pp `json:"p"`
}

// NewCatalog refuses a detail type holding a pointer to itself, within a
// second.
func TestNewCatalogRefusesATransparentCycle(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		_, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{
			"job_odd": {Status: http.StatusConflict, Remediation: "Read the job again.", Detail: reflect.TypeFor[cycleDetail]()},
		})
		done <- err
	}()
	select {
	case err := <-done:
		if want := "type httpwire_test.pp enters a cycle"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("NewCatalog answered %v, want an error holding %q", err, want)
		}
	case <-time.After(time.Second):
		t.Fatal("NewCatalog did not end within a second")
	}
}

// stampRef carries time.Time's JSON methods through an embedded pointer.
type stampRef struct {
	*time.Time
}

// ipRef carries net.IP's text methods through an embedded pointer.
type ipRef struct {
	*net.IP
}

// ipValues is an ipRef listing the one address it takes.
type ipValues struct {
	*net.IP
}

func (ipValues) Values() []string { return []string{"192.0.2.1"} }

// deepIP carries net.IP's text methods two embeddings down: a value, then
// a pointer.
type deepIP struct {
	ipRef
}

// streamRef streams itself through its pointer alone, so encoding/json
// writes a value it cannot address through the MarshalJSON it promotes
// from an embedded pointer.
type streamRef struct {
	*time.Time
}

func (*streamRef) MarshalJSONTo(enc *jsontext.Encoder) error {
	return enc.WriteToken(jsontext.String("s"))
}

// ipByValue carries net.IP's text methods through a value embedding.
type ipByValue struct {
	net.IP
}

// timeCodec is a JSON codec interface, which a *time.Time satisfies.
type timeCodec interface {
	json.Marshaler
	json.Unmarshaler
}

// codecWrap carries its JSON methods through an embedded interface.
type codecWrap struct {
	timeCodec
}

// Derive refuses, on the side a row carries it, a type whose JSON or text
// method, or a key's or query value's text method, is promoted through an
// embedded pointer or interface at any depth, which a nil embedding cannot
// call, before any Values check calls it; a pointer to the codec type, a
// value embedding and an own writer shadowing the embedded one are taken.
func TestDeriveRefusesCodecsThroughNilEmbeddings(t *testing.T) {
	const refused = "through an embedded pointer or interface, which may be nil when encoding/json calls it"
	send := httpwire.Endpoint{Name: "items.send", Method: http.MethodPost, Path: "/items/send"}
	get := httpwire.Endpoint{Name: "items.get", Method: http.MethodGet, Path: "/items"}
	with := func(ep httpwire.Endpoint, f func(*httpwire.Endpoint)) httpwire.Endpoint { f(&ep); return ep }
	type (
		stampMember struct {
			A stampRef `json:"a"`
		}
		ipMember struct {
			A ipRef `json:"a"`
		}
		valuesMember struct {
			A ipValues `json:"a"`
		}
		deepMember struct {
			A deepIP `json:"a"`
		}
		wrapMember struct {
			A codecWrap `json:"a"`
		}
		streamMember struct {
			A streamRef `json:"a"`
		}
		streamAddressed struct {
			P *streamRef  `json:"p"`
			L []streamRef `json:"l"`
		}
		ipQuery struct {
			At ipRef `json:"at"`
		}
		ipKeyed struct {
			M map[ipRef]int `json:"m"`
		}
		plainIP struct {
			A *net.IP   `json:"a,omitempty"`
			B ipByValue `json:"b"`
		}
	)
	for name, tc := range map[string]struct {
		ep   httpwire.Endpoint
		want string // "" accepts
	}{
		"a request member reading JSON through a pointer":    {with(send, func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[stampMember]() }), "httpwire_test.stampRef has time.Time's UnmarshalJSON " + refused},
		"an answer member writing JSON through a pointer":    {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[stampMember]() }), "httpwire_test.stampRef has time.Time's MarshalJSON " + refused},
		"a request member reading text through a pointer":    {with(send, func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[ipMember]() }), "httpwire_test.ipRef has net.IP's UnmarshalText " + refused},
		"a request member with Values beside its reader":     {with(send, func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[valuesMember]() }), "httpwire_test.ipValues has net.IP's UnmarshalText " + refused},
		"an answer member with Values beside its writer":     {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[valuesMember]() }), "httpwire_test.ipValues has net.IP's AppendText " + refused},
		"a reader two embeddings down":                       {with(send, func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[deepMember]() }), "httpwire_test.deepIP has net.IP's UnmarshalText " + refused},
		"a pointer-only stream held by value":                {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[streamMember]() }), "holds httpwire_test.streamRef by value, where encoding/json may not address it, and that type's preferred writer MarshalJSONTo needs an address"},
		"a pointer-only stream where it is addressed":        {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[streamAddressed]() }), ""},
		"a writer through an embedded interface":             {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[wrapMember]() }), "httpwire_test.codecWrap has httpwire_test.timeCodec's MarshalJSON " + refused},
		"a query value read through a pointer":               {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[job](); e.Query = reflect.TypeFor[ipQuery]() }), "httpwire_test.ipRef has net.IP's UnmarshalText " + refused},
		"a request key read through a pointer":               {with(send, func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[ipKeyed]() }), "httpwire_test.ipRef has net.IP's UnmarshalText " + refused},
		"an answer key written through a pointer":            {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[ipKeyed]() }), "httpwire_test.ipRef has net.IP's AppendText " + refused},
		"a Null's answer through an embedded pointer":        {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[struct{ *httpwire.Null[[]job] }]() }), "MarshalJSON " + refused},
		"a Null's request through an embedded pointer":       {with(send, func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[jobsNilDigest]() }), "httpwire_test.job]'s UnmarshalJSON " + refused},
		"an own writer shadowing a Null's through a pointer": {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[jobsNilDigest]() }), ""},
		"a request holding the codec type itself":            {with(send, func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[plainIP]() }), ""},
		"an answer holding the codec type itself":            {with(get, func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[plainIP]() }), ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := deriveWithin(t, tc.ep)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("Derive refused the row: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("Derive answered %v, want an error holding %q", err, tc.want)
			}
		})
	}
}

// NewCatalog refuses a detail type writing its JSON through an embedded
// pointer.
func TestNewCatalogRefusesADetailCodecThroughANilEmbedding(t *testing.T) {
	type stampDetail struct {
		A stampRef `json:"a"`
	}
	_, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{
		"job_odd": {Status: http.StatusConflict, Remediation: "Read the job again.", Detail: reflect.TypeFor[stampDetail]()},
	})
	if want := "httpwire_test.stampRef has time.Time's MarshalJSON through an embedded pointer or interface"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("NewCatalog answered %v, want an error holding %q", err, want)
	}
}

// descUnion's one case describes its member p with a struct that also
// carries a Null's JSON methods through an embedded pointer and a Refusal,
// neither of which the binder or a writer ever calls.
type descUnion struct {
	Kind string `json:"kind"`
	P    int    `json:"p,omitempty"`
}

func (descUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[descCase]()}
}

type descCase struct {
	*httpwire.Null[int] `json:"-"`
	P                   int `json:"p,omitempty"`
}

func (descCase) Refusal() string { return "case_odd" }

// A union case's struct describes its members and is never a value: Derive
// reads its members' types, on both sides, and none of the struct's own
// methods.
func TestAUnionCaseDescribesOnlyItsMembers(t *testing.T) {
	for name, ep := range map[string]httpwire.Endpoint{
		"a request": {Name: "items.send", Method: http.MethodPost, Path: "/items/send", Request: reflect.TypeFor[descUnion]()},
		"an answer": {Name: "items.get", Method: http.MethodGet, Path: "/items", Response: reflect.TypeFor[descUnion]()},
	} {
		t.Run(name, func(t *testing.T) {
			if err := deriveWithin(t, ep); err != nil {
				t.Errorf("Derive refused the row: %v", err)
			}
		})
	}
}

// listUnion holds its case's page as raw JSON; the case's struct writes
// its own JSON, which no writer calls.
type listUnion struct {
	Kind string          `json:"kind"`
	Page json.RawMessage `json:"page,omitempty"`
}

func (listUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[listCase]()}
}

type listCase struct {
	Page httpwire.List[job] `json:"page"`
}

func (listCase) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }

// Derive refuses a List a union case's member carries, which no page rule
// reads, whatever the case's struct writes itself as.
func TestDeriveRefusesAListInACaseMember(t *testing.T) {
	err := deriveWithin(t, httpwire.Endpoint{Name: "items.get", Method: http.MethodGet, Path: "/items", Response: reflect.TypeFor[listUnion]()})
	if want := "carries a List its page rules do not read"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Derive answered %v, want an error holding %q", err, want)
	}
}

// rawSetUnion and ptrSetUnion hold their case's set as raw JSON, by value
// and through a pointer; typedSetUnion holds it as its type.
type (
	rawSetUnion struct {
		Kind string          `json:"kind"`
		Tags json.RawMessage `json:"tags,omitempty"`
	}
	ptrSetUnion struct {
		Kind string           `json:"kind"`
		Tags *json.RawMessage `json:"tags,omitempty"`
	}
	typedSetUnion struct {
		Kind string `json:"kind"`
		Tags tagSet `json:"tags,omitempty"`
	}
	setCase struct {
		Tags tagSet `json:"tags,omitempty"`
	}
)

func (rawSetUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[setCase]()}
}

func (ptrSetUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[setCase]()}
}

func (typedSetUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[setCase]()}
}

// Derive refuses, on both sides, a set a union case describes in a member
// the union holds as raw JSON, whose bytes the binder neither sorts nor
// rids of repeats, and takes the set held as its type.
func TestDeriveRefusesASetInARawCasePayload(t *testing.T) {
	const refused = "which holds a set, but it holds the member as raw JSON"
	for name, tc := range map[string]struct {
		typ  reflect.Type
		want string // "" accepts
	}{
		"raw JSON":                   {reflect.TypeFor[rawSetUnion](), refused},
		"raw JSON through a pointer": {reflect.TypeFor[ptrSetUnion](), refused},
		"the set's own type":         {reflect.TypeFor[typedSetUnion](), ""},
	} {
		for side, ep := range map[string]httpwire.Endpoint{
			"request": {Name: "items.send", Method: http.MethodPost, Path: "/items/send", Request: tc.typ},
			"answer":  {Name: "items.get", Method: http.MethodGet, Path: "/items", Response: tc.typ},
		} {
			t.Run(name+" in a "+side, func(t *testing.T) {
				err := deriveWithin(t, ep)
				switch {
				case tc.want == "" && err != nil:
					t.Errorf("Derive refused the row: %v", err)
				case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
					t.Errorf("Derive answered %v, want an error holding %q", err, tc.want)
				}
			})
		}
	}
}

// countedReads counts countedText's reads.
var countedReads int

// countedText reads a JSON string and counts each read.
type countedText struct{ S string }

func (c *countedText) UnmarshalJSON(b []byte) error {
	countedReads++
	return json.Unmarshal(b, &c.S)
}

// countUnion holds its case's member as its type.
type countUnion struct {
	Kind string      `json:"kind"`
	C    countedText `json:"c,omitzero"`
}

func (countUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[countCase]()}
}

type countCase struct {
	C countedText `json:"c,omitzero"`
}

// The binder reads a union case's member, which the union holds as its
// type, through that type's JSON reader once, a null included: in the
// request's decode, when it succeeds.
func TestAUnionReadsATypedCaseMemberOnce(t *testing.T) {
	for name, body := range map[string]string{"a string": `{"kind":"a","c":"x"}`, "a null": `{"kind":"a","c":null}`} {
		t.Run(name, func(t *testing.T) {
			countedReads = 0
			if _, refused := httpwire.DecodeBodyAs(reflect.TypeFor[countUnion](), []byte(body)); len(refused) != 0 {
				t.Fatalf("refused %v", refused)
			}
			if countedReads != 1 {
				t.Errorf("the member's reader ran %d times, want once", countedReads)
			}
		})
	}
}

var nullCountedReads int

// nullCounted reads a JSON string, refuses null, and counts each read.
type nullCounted struct{ S string }

func (n *nullCounted) UnmarshalJSON(b []byte) error {
	nullCountedReads++
	if string(b) == "null" {
		return errors.New("null")
	}
	return json.Unmarshal(b, &n.S)
}

// pointerSlotUnion holds behind a pointer a member its case names by
// value, so encoding/json takes a null into it without the reader.
type pointerSlotUnion struct {
	Kind string       `json:"kind"`
	C    *nullCounted `json:"c,omitempty"`
}

func (pointerSlotUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[nullCountedCase]()}
}

// pointersSlotUnion holds the same member behind two pointers.
type pointersSlotUnion struct {
	Kind string        `json:"kind"`
	C    **nullCounted `json:"c,omitempty"`
}

func (pointersSlotUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[nullCountedCase]()}
}

type nullCountedCase struct {
	C nullCounted `json:"c"`
}

// A union holding a case member behind pointers is held to the case
// type's JSON reader on a null, which encoding/json takes into the first
// pointer without it, and reads any other value once, in the request's
// decode, when that decode succeeds.
func TestAUnionHoldsANullToItsCaseMembersReader(t *testing.T) {
	for name, tc := range map[string]struct {
		union   reflect.Type
		body    string
		refused []errcode.Field
		reads   int
	}{
		"a null":                   {reflect.TypeFor[pointerSlotUnion](), `{"kind":"a","c":null}`, []errcode.Field{{Path: "c", Code: errcode.FieldMalformed}}, 1},
		"a string":                 {reflect.TypeFor[pointerSlotUnion](), `{"kind":"a","c":"x"}`, nil, 1},
		"a null behind pointers":   {reflect.TypeFor[pointersSlotUnion](), `{"kind":"a","c":null}`, []errcode.Field{{Path: "c", Code: errcode.FieldMalformed}}, 1},
		"a string behind pointers": {reflect.TypeFor[pointersSlotUnion](), `{"kind":"a","c":"x"}`, nil, 1},
	} {
		t.Run(name, func(t *testing.T) {
			nullCountedReads = 0
			_, refused := httpwire.DecodeBodyAs(tc.union, []byte(tc.body))
			if !slices.EqualFunc(refused, tc.refused, func(a, b errcode.Field) bool { return a.Path == b.Path && a.Code == b.Code }) {
				t.Errorf("refused %v, want %v", refused, tc.refused)
			}
			if nullCountedReads != tc.reads {
				t.Errorf("the member's reader ran %d times, want %d", nullCountedReads, tc.reads)
			}
		})
	}
}

// shoutKey writes its own text LOUD, reads only ok, and lists LOUD as its
// one value.
type shoutKey int

func (shoutKey) MarshalText() ([]byte, error) { return []byte("LOUD"), nil }

func (k *shoutKey) UnmarshalText(b []byte) error {
	if string(b) != "ok" {
		return errors.New("not ok")
	}
	*k = 1
	return nil
}

func (shoutKey) Values() []string { return []string{"LOUD"} }

// An answer type's Values are held to the text its writer writes, and a
// request type's to its reader, as a value and as a map key.
func TestValuesAreHeldToTheSideTheyCross(t *testing.T) {
	const refused = "type httpwire_test.shoutKey has Values listing \"LOUD\", which its type refuses"
	type (
		shoutValue struct {
			V shoutKey `json:"v"`
		}
		shoutMap struct {
			M map[shoutKey]int `json:"m"`
		}
	)
	for name, typ := range map[string]reflect.Type{"a value": reflect.TypeFor[shoutValue](), "a key": reflect.TypeFor[shoutMap]()} {
		t.Run(name, func(t *testing.T) {
			if ps := httpwire.AnswerTypeProblems(typ); len(ps) != 0 {
				t.Errorf("answer problems %q, want none", ps)
			}
			if ps := httpwire.RequestTypeProblems(typ); !slices.ContainsFunc(ps, func(p string) bool { return strings.Contains(p, refused) }) {
				t.Errorf("request problems %q, want one holding %q", ps, refused)
			}
		})
	}
}

// textUnion writes itself as text, so an answer carries none of its
// members, while a request reads them.
type textUnion struct {
	Kind string          `json:"kind"`
	Tags json.RawMessage `json:"tags,omitempty"`
}

func (textUnion) MarshalText() ([]byte, error) { return []byte("t"), nil }

func (textUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[setCase]()}
}

// Derive checks a union's cases on the side its members carry it alone:
// textUnion's raw set is refused in a request, which reads its members,
// and not in an answer, which its text writer carries.
func TestAUnionIsCheckedWhereItsMembersCarryIt(t *testing.T) {
	const refused = "holds the member as raw JSON"
	ut := reflect.TypeFor[textUnion]()
	if ps := httpwire.AnswerTypeProblems(ut); len(ps) != 0 {
		t.Errorf("answer problems %q, want none", ps)
	}
	if ps := httpwire.RequestTypeProblems(ut); !slices.ContainsFunc(ps, func(p string) bool { return strings.Contains(p, refused) }) {
		t.Errorf("request problems %q, want one holding %q", ps, refused)
	}
}

// ptrWriter writes itself only through its pointer.
type ptrWriter struct {
	N int `json:"n"`
}

func (*ptrWriter) MarshalJSON() ([]byte, error) { return []byte(`{"n":0}`), nil }

// ownPayload writes itself whole, so the ptrWriter it holds by value is
// never handed to encoding/json.
type ownPayload struct {
	W ptrWriter `json:"w"`
}

func (ownPayload) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }

// ambA and ambB both name X; ownAmbiguous embeds both, which drops X, but
// reads its own JSON.
type (
	ambA         struct{ X int }
	ambB         struct{ X int }
	ownAmbiguous struct {
		ambA
		ambB
	}
)

func (*ownAmbiguous) UnmarshalJSON([]byte) error { return nil }

// opaqueUnion holds each case's body as raw JSON, of a type with its own
// form on the side the row carries it.
type opaqueUnion struct {
	Kind string          `json:"kind"`
	Body json.RawMessage `json:"body,omitempty"`
}

func (opaqueUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"w": reflect.TypeFor[writesCase](), "r": reflect.TypeFor[readsCase]()}
}

type (
	writesCase struct {
		Body ownPayload `json:"body,omitzero"`
	}
	readsCase struct {
		Body ownAmbiguous `json:"body,omitzero"`
	}
)

// A union case's member whose type has its own form on a side owns that
// form: Derive holds none of its fields there, while a pointer-only writer
// held by value where encoding/json writes it is still refused.
func TestAnOpaqueCaseMemberOwnsItsForm(t *testing.T) {
	type heldByValue struct {
		W ptrWriter `json:"w"`
	}
	for name, tc := range map[string]struct {
		ep   httpwire.Endpoint
		want string // "" accepts
	}{
		"an answer case member writing itself": {httpwire.Endpoint{Name: "items.get", Method: http.MethodGet, Path: "/items", Response: reflect.TypeFor[opaqueUnion]()}, ""},
		"a request case member reading itself": {httpwire.Endpoint{Name: "items.send", Method: http.MethodPost, Path: "/items/send", Request: reflect.TypeFor[opaqueUnion]()}, ""},
		"a pointer-only writer held by value":  {httpwire.Endpoint{Name: "items.get", Method: http.MethodGet, Path: "/items", Response: reflect.TypeFor[heldByValue]()}, "holds httpwire_test.ptrWriter by value"},
	} {
		t.Run(name, func(t *testing.T) {
			err := deriveWithin(t, tc.ep)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("Derive refused the row: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("Derive answered %v, want an error holding %q", err, tc.want)
			}
		})
	}
}

// jobsNilDigest embeds a pointer to a Null that a value leaves nil, and
// writes itself as one object.
type jobsNilDigest struct {
	*httpwire.Null[[]job]
}

func (jobsNilDigest) MarshalJSON() ([]byte, error) { return []byte(`{"digest":"nil"}`), nil }

// A type that embeds a Null and declares its own JSON writer is written by
// that writer, not as the Null's V, with a nil embedded pointer never
// called through, and the answer check holds what it writes to the JSON
// grammar alone, as it holds every form a type's own writer writes.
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
	for typ, body := range map[reflect.Type]string{reflect.TypeFor[jobsDigest](): `{"digest":"d"}`, reflect.TypeFor[jobsNilDigest](): `{"digest":"nil"}`} {
		if got := httpwire.CheckAnswerAs(typ, []byte(body)); len(got) != 0 {
			t.Errorf("the answer check refused %s's own answer %s: %v", typ, body, got)
		}
	}
}

// statusWrap embeds a pointer to a Status that a value leaves nil.
type statusWrap struct {
	*httpwire.Status[jobAnswer]
}

// statusVal embeds a Status by value.
type statusVal struct {
	httpwire.Status[jobAnswer]
}

// Bind writes a type that only embeds a Status, by value or through a
// pointer, and a pointer to a Status, as a plain body, as KeepAnswer keeps
// it: no Location or ETag is lifted out, and the Status's Code is a member.
func TestBindWritesAnEmbeddedStatusAsABody(t *testing.T) {
	set := &httpwire.Status[jobAnswer]{Body: jobAnswer{ID: "j1"}, Location: "/api/jobs/j1", ETag: `"e1"`, Code: http.StatusCreated}
	const body = `{"Body":{"id":"j1","pad":""},"Location":"/api/jobs/j1","ETag":"\"e1\"","Code":201}`
	c := newCase(t)
	row := func(verb string, typ reflect.Type) httpwire.Endpoint {
		return httpwire.Endpoint{Name: "notes." + verb, Method: http.MethodGet, Path: "/notes/" + verb, Summary: "Read it", Description: "Reads it.", Response: typ, Access: public}
	}
	c.tb.Endpoints = append(c.tb.Endpoints,
		row("wrapped", reflect.TypeFor[statusWrap]()), row("valued", reflect.TypeFor[statusVal]()), row("pointed", reflect.TypeFor[*httpwire.Status[jobAnswer]]()))
	c.extra = append(c.extra,
		httpwire.Bind("notes.wrapped", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (statusWrap, error) {
			return statusWrap{set}, nil
		}),
		httpwire.Bind("notes.valued", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (statusVal, error) {
			return statusVal{*set}, nil
		}),
		httpwire.Bind("notes.pointed", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (*httpwire.Status[jobAnswer], error) {
			return set, nil
		}))
	api := c.mustBuild(t)
	for _, verb := range []string{"wrapped", "valued", "pointed"} {
		rec := answer(api, request(http.MethodGet, "/api/notes/"+verb, ""))
		if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" || rec.Header().Get("ETag") != "" || !jsonSame(t, rec.Body.Bytes(), []byte(body)) {
			t.Errorf("%s answered %d, Location %q, ETag %q, %s; want the plain 200 answer %s", verb, rec.Code, rec.Header().Get("Location"), rec.Header().Get("ETag"), rec.Body, body)
		}
	}
}

// KeepAnswer keeps a type that only embeds a Status, or a pointer to a
// Status, as a plain body, as Bind writes it: the Status's fields are the
// body's members, no Location or ETag is lifted out, and a nil embedding
// calls none of the Status's methods.
func TestKeepAnswerReadsAnEmbeddedStatusAsABody(t *testing.T) {
	set := &httpwire.Status[jobAnswer]{Body: jobAnswer{ID: "j1"}, Location: "/api/jobs/j1", ETag: `"e1"`, Code: http.StatusCreated}
	for name, tc := range map[string]struct {
		resp any
		body string
	}{
		"a nil embedding":       {statusWrap{}, `{}`},
		"a set embedding":       {statusWrap{set}, `{"Body":{"id":"j1","pad":""},"Location":"/api/jobs/j1","ETag":"\"e1\"","Code":201}`},
		"a pointer to a Status": {set, `{"Body":{"id":"j1","pad":""},"Location":"/api/jobs/j1","ETag":"\"e1\"","Code":201}`},
		"a by-value embedding":  {statusVal{*set}, `{"Body":{"id":"j1","pad":""},"Location":"/api/jobs/j1","ETag":"\"e1\"","Code":201}`},
	} {
		t.Run(name, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			var ans httpwire.KeptAnswer
			var kept bool
			kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				ans, kept, _ = httpwire.KeepAnswer(ctx, tc.resp, nil)
				return jobAnswer{}, nil
			}
			kf.noCommit = true
			kf.quickJob(testKey("sw"))
			if !kept || ans.Status != http.StatusOK || ans.Code != "" || ans.Location != "" || ans.ETag != "" || !jsonSame(t, ans.Body, []byte(tc.body)) {
				t.Errorf("KeepAnswer kept %t %d %q, Location %q, ETag %q, body %s; want the plain 200 answer %s", kept, ans.Status, ans.Code, ans.Location, ans.ETag, ans.Body, tc.body)
			}
		})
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
