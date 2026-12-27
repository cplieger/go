package httpserver_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

type payload struct {
	Name string `json:"name"`
}

func TestRequireMethod_match(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	if !httpserver.RequireMethod(rr, req, nil, http.MethodPost) {
		t.Error("RequireMethod = false, want true on match")
	}
	if rr.Body.Len() != 0 {
		t.Errorf("wrote a body on match: %s", rr.Body.String())
	}
}

func TestRequireMethod_mismatch(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if httpserver.RequireMethod(rr, req, nil, http.MethodPost) {
		t.Error("RequireMethod = true, want false on mismatch")
	}
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("code = %d, want 405", rr.Code)
	}
	// RFC 9110 requires a 405 to carry an Allow header naming the permitted method.
	if allow := rr.Header().Get("Allow"); allow != http.MethodPost {
		t.Errorf("Allow header = %q, want %q", allow, http.MethodPost)
	}
	var got httpserver.ErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Code != "method_not_allowed" {
		t.Errorf("code = %q, want method_not_allowed", got.Code)
	}
}

// RequireMethod is built on MethodNotAllowed, which renders a LIST. This pins
// the single-method response byte for byte — header value, status, and raw body
// — so the multi-method rendering can never change what today's single-method
// callers (subflux's RequirePOST/RequireGET, marotte's requirePOST) emit.
func TestRequireMethod_singleMethodResponseIsByteIdentical(t *testing.T) {
	const wantBody = `{"code":"method_not_allowed","message":"method not allowed",` +
		`"remediation":"Resend with a method the Allow header lists.","request_id":"rid-1"}` + "\n"
	cases := []struct {
		name     string
		required string
	}{
		{"post", http.MethodPost},
		{"get", http.MethodGet},
		{"delete", http.MethodDelete},
		// A method token is case-sensitive (RFC 9110 9.1): the header echoes
		// exactly what the caller passed, never a canonicalized spelling.
		{"lowercase verbatim", "post"},
		// Garbage in: an empty required method still emits the header, with the
		// empty value the spec defines as "no methods allowed".
		{"empty", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodOptions, "/", nil)
			req = req.WithContext(httpserver.WithRequestID(req.Context(), "rid-1"))
			if httpserver.RequireMethod(rr, req, nil, tc.required) {
				t.Fatalf("RequireMethod = true, want false (OPTIONS vs %q)", tc.required)
			}
			allow, ok := rr.Header()["Allow"]
			if !ok {
				t.Fatal("no Allow header on the 405 (RFC 9110 makes it mandatory)")
			}
			if len(allow) != 1 || allow[0] != tc.required {
				t.Errorf("Allow = %q, want exactly [%q]", allow, tc.required)
			}
			if rr.Code != http.StatusMethodNotAllowed {
				t.Errorf("code = %d, want 405", rr.Code)
			}
			if got := rr.Body.String(); got != wantBody {
				t.Errorf("body = %q, want %q", got, wantBody)
			}
			if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			if nosniff := rr.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", nosniff)
			}
		})
	}
}

// MethodNotAllowed is the rejection half a multi-method route needs: the 405
// names every permitted method, which a single-method guard cannot express.
func TestMethodNotAllowed_multiMethodAllow(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodHead, "/beat/x", nil)
	httpserver.MethodNotAllowed(nil, http.MethodGet, http.MethodPost).ServeHTTP(rr, req)

	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("code = %d, want 405", rr.Code)
	}
	if allow := rr.Header().Get("Allow"); allow != "GET, POST" {
		t.Errorf("Allow = %q, want %q", allow, "GET, POST")
	}
	var got httpserver.ErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Code != "method_not_allowed" || got.Message != "method not allowed" {
		t.Errorf("body = %+v, want the standard method_not_allowed envelope", got)
	}
}

// An Allow header is mandatory on a 405 even when nothing is permitted: RFC
// 9110 10.2.1 defines the empty field value as "the resource allows no
// methods". Omitting the header entirely would violate the MUST.
func TestMethodNotAllowed_noMethodsStillSetsEmptyAllow(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/disabled", nil)
	httpserver.MethodNotAllowed(nil).ServeHTTP(rr, req)

	values, ok := rr.Header()["Allow"]
	if !ok {
		t.Fatal("Allow header absent; RFC 9110 requires it on every 405")
	}
	if len(values) != 1 || values[0] != "" {
		t.Errorf("Allow = %q, want exactly one empty value", values)
	}
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("code = %d, want 405", rr.Code)
	}
}

// Both hand the refusal to the app's own writer, with the Allow header already set.
func TestAMethodRefusalInTheAppsOwnForm(t *testing.T) {
	for name, refuse := range map[string]func(errs httpserver.ErrorResponder, w http.ResponseWriter, r *http.Request){
		"MethodNotAllowed": func(errs httpserver.ErrorResponder, w http.ResponseWriter, r *http.Request) {
			httpserver.MethodNotAllowed(errs, http.MethodPost).ServeHTTP(w, r)
		},
		"RequireMethod": func(errs httpserver.ErrorResponder, w http.ResponseWriter, r *http.Request) {
			if httpserver.RequireMethod(w, r, errs, http.MethodPost) {
				t.Error("RequireMethod = true for another method")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			rec := httptest.NewRecorder()
			refuse(func(w http.ResponseWriter, _ *http.Request, status int, code errcode.Code, msg string) {
				calls++
				if status != http.StatusMethodNotAllowed || code != "method_not_allowed" || msg != "method not allowed" || w.Header().Get("Allow") != "POST" {
					t.Errorf("the writer gets %d, %q, %q, Allow %q", status, code, msg, w.Header().Get("Allow"))
				}
			}, rec, httptest.NewRequest(http.MethodGet, "/", nil))
			if calls != 1 || rec.Body.Len() != 0 {
				t.Errorf("the writer was called %d times, and %q was written beside it", calls, rec.Body)
			}
		})
	}
}

func TestSetAllow(t *testing.T) {
	cases := []struct {
		name    string
		allowed []string
		want    string
	}{
		{"single", []string{http.MethodPost}, "POST"},
		{"pair joined with comma space", []string{http.MethodGet, http.MethodPost}, "GET, POST"},
		{"caller order preserved", []string{http.MethodPost, http.MethodGet}, "POST, GET"},
		{"three", []string{http.MethodGet, http.MethodPut, http.MethodDelete}, "GET, PUT, DELETE"},
		// A sender must not generate an empty list element (RFC 9110 5.6.1.1),
		// so a blank from a config-built set is dropped rather than rendered.
		{"empty entries dropped", []string{http.MethodGet, "", http.MethodPost}, "GET, POST"},
		{"only empty entries", []string{"", ""}, ""},
		// The field names a set, so a doubled entry collapses.
		{"exact duplicates collapsed", []string{http.MethodGet, http.MethodGet, http.MethodPost}, "GET, POST"},
		// Case-sensitive (RFC 9110 9.1): distinct spellings are distinct tokens.
		{"case is not folded", []string{"GET", "get"}, "GET, get"},
		{"none", nil, ""},
		// HEAD is never implied by GET; the route advertises what it serves.
		{"head not implied", []string{http.MethodGet}, "GET"},
		{"head when explicit", []string{http.MethodGet, http.MethodHead}, "GET, HEAD"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			httpserver.SetAllow(rr, tc.allowed...)
			values, ok := rr.Header()["Allow"]
			if !ok {
				t.Fatal("SetAllow did not set the Allow header")
			}
			if len(values) != 1 || values[0] != tc.want {
				t.Errorf("Allow = %q, want exactly [%q]", values, tc.want)
			}
		})
	}
}

// SetAllow replaces, never appends: a route that re-advertises its set (a
// middleware and the handler both naming it) must not emit two Allow fields.
func TestSetAllow_replacesAnyExistingValue(t *testing.T) {
	rr := httptest.NewRecorder()
	rr.Header().Set("Allow", "PATCH")
	httpserver.SetAllow(rr, http.MethodGet, http.MethodPost)
	if values := rr.Header()["Allow"]; len(values) != 1 || values[0] != "GET, POST" {
		t.Errorf("Allow = %q, want exactly [%q]", values, "GET, POST")
	}
}

func TestDecodeBody_rejectsTrailingData(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"second json value", `{"a":1}{"b":2}`},
		{"trailing junk", `{"a":1} junk`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			var p payload
			if httpserver.DecodeBody(rr, req, &p, "exactly one value") {
				t.Error("DecodeBody = true, want false for trailing data after the first value")
			}
			if rr.Code != http.StatusBadRequest {
				t.Errorf("code = %d, want 400", rr.Code)
			}
			var got httpserver.ErrorResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got.Code != "bad_request" || got.Message != "exactly one value" {
				t.Errorf("body = %+v, want code=bad_request error='exactly one value'", got)
			}
		})
	}
}

func TestDecodeBody_success(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"neo"}`))
	var p payload
	if !httpserver.DecodeBody(rr, req, &p, "bad body") {
		t.Fatal("DecodeBody = false, want true")
	}
	if p.Name != "neo" {
		t.Errorf("Name = %q, want neo", p.Name)
	}
}

func TestDecodeBody_invalidJSON(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{not json`))
	var p payload
	if httpserver.DecodeBody(rr, req, &p, "bad body") {
		t.Error("DecodeBody = true, want false on invalid JSON")
	}
	if rr.Code != http.StatusBadRequest {
		t.Errorf("code = %d, want 400", rr.Code)
	}
	var got httpserver.ErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Code != "bad_request" || got.Message != "bad body" {
		t.Errorf("body = %+v, want code=bad_request error='bad body'", got)
	}
}

func TestDecodeBody_tooLarge(t *testing.T) {
	big := `{"name":"` + strings.Repeat("x", int(httpserver.MaxJSONBody)) + `"}`
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(big))
	var p payload
	if httpserver.DecodeBody(rr, req, &p, "too big") {
		t.Error("DecodeBody = true, want false for oversize body")
	}
	if rr.Code != http.StatusBadRequest {
		t.Errorf("code = %d, want 400", rr.Code)
	}
}

func TestLimitBody_readPastLimitErrors(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("0123456789"))
	httpserver.LimitBody(rr, req, 4)
	if _, err := io.ReadAll(req.Body); err == nil {
		t.Error("reading past the limit did not error")
	}
}

func TestLimitBody_withinLimitReadsFully(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("abc"))
	httpserver.LimitBody(rr, req, 16)
	b, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(b) != "abc" {
		t.Errorf("read %q, want abc", b)
	}
}

// DecodeJSONInto is the mechanism behind DecodeBody, exposed for apps with their
// own error taxonomy / cap: it writes NOTHING and returns a typed error.
func TestDecodeJSONInto_success(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"morpheus"}`))
	var p payload
	if err := httpserver.DecodeJSONInto(rr, req, &p, httpserver.MaxJSONBody); err != nil {
		t.Fatalf("DecodeJSONInto err = %v, want nil", err)
	}
	if p.Name != "morpheus" {
		t.Errorf("Name = %q, want morpheus", p.Name)
	}
	if rr.Body.Len() != 0 {
		t.Errorf("DecodeJSONInto wrote a response: %s", rr.Body.String())
	}
}

func TestDecodeJSONInto_malformedReturnsError(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{not json`))
	var p payload
	err := httpserver.DecodeJSONInto(rr, req, &p, httpserver.MaxJSONBody)
	if err == nil {
		t.Fatal("DecodeJSONInto err = nil, want a decode error")
	}
	if rr.Body.Len() != 0 {
		t.Errorf("DecodeJSONInto wrote a response on error: %s", rr.Body.String())
	}
}

// Any second JSON value after the first, an object, a scalar, an array or
// null, is trailing data, not a type error.
func TestDecodeJSONInto_trailingDataIsTrailingData(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"object", `{"name":"a"}{"name":"b"}`},
		{"scalar", `{"name":"a"}42`},
		{"array", `{"name":"a"}[1]`},
		{"null", `{"name":"a"}null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			var p payload
			err := httpserver.DecodeJSONInto(rr, req, &p, httpserver.MaxJSONBody)
			if reasonOf(err) != httpserver.DecodeTrailingData {
				t.Fatalf("err = %v, want reason trailing_data", err)
			}
		})
	}
}

// The oversize case surfaces as a *http.MaxBytesError so a caller can map it to
// 413 (as marotte does) while a malformed body maps to 400.
func TestDecodeJSONInto_oversizeIsMaxBytesError(t *testing.T) {
	body := `{"name":"` + strings.Repeat("x", 64) + `"}`
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	var p payload
	err := httpserver.DecodeJSONInto(rr, req, &p, 16)
	if _, isTooLarge := errors.AsType[*http.MaxBytesError](err); !isTooLarge {
		t.Fatalf("err = %v (%T), want a *http.MaxBytesError", err, err)
	}
}

// The cap is the caller's, not the fixed MaxJSONBody — a body under the given
// cap decodes even when it would exceed a smaller one.
func TestDecodeJSONInto_customCap(t *testing.T) {
	body := `{"name":"` + strings.Repeat("y", 200) + `"}`
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	var p payload
	if err := httpserver.DecodeJSONInto(rr, req, &p, 4096); err != nil {
		t.Fatalf("DecodeJSONInto err = %v, want nil under a 4 KiB cap", err)
	}
	if len(p.Name) != 200 {
		t.Errorf("Name len = %d, want 200", len(p.Name))
	}
}

// decodeOverWire POSTs body to a real server whose handler runs
// DecodeJSONInto into a fresh *T under maxBytes, and returns the error the
// handler saw and the value it decoded.
func decodeOverWire[T any](t *testing.T, body string, maxBytes int64) (T, error) {
	t.Helper()
	var (
		got T
		err error
	)
	synctest.Test(t, func(t *testing.T) {
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			err = httpserver.DecodeJSONInto(w, r, &got, maxBytes)
			w.WriteHeader(http.StatusNoContent)
		}))
		postOverWire(t, srv, body)
	})
	return got, err
}

// decodeBodyOverWire POSTs body to a real server whose handler runs
// DecodeBody into a fresh *T, and returns the decoded value and the
// response's status and envelope.
func decodeBodyOverWire[T any](t *testing.T, body string) (T, int, httpserver.ErrorResponse) {
	t.Helper()
	var (
		got    T
		status int
		er     httpserver.ErrorResponse
	)
	synctest.Test(t, func(t *testing.T) {
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if httpserver.DecodeBody(w, r, &got, "bad body") {
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		resp := postOverWire(t, srv, body)
		status = resp.status
		if status != http.StatusNoContent {
			if err := json.Unmarshal(resp.body, &er); err != nil {
				t.Fatalf("error envelope is not JSON: %v (raw=%q)", err, resp.body)
			}
		}
	})
	return got, status, er
}

type wireResponse struct {
	status int
	body   []byte
}

func postOverWire(t *testing.T, srv *httptest.Server, body string) wireResponse {
	t.Helper()
	client := srv.Client() // starts the server, which sets srv.URL
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return wireResponse{status: resp.StatusCode, body: raw}
}

func nestedArrays(depth int) string {
	return strings.Repeat("[", depth) + strings.Repeat("]", depth)
}

func zeroArray(n int) string {
	return "[" + strings.TrimSuffix(strings.Repeat("0,", n), ",") + "]"
}

// wireOutcome is what DecodeJSONInto returned for one body and what
// DecodeBody answered for the same body, both into a fresh *T.
type wireOutcome struct {
	err      error
	envelope httpserver.ErrorResponse
	status   int
}

func decodeBoth[T any](t *testing.T, body string) wireOutcome {
	t.Helper()
	_, err := decodeOverWire[T](t, body, httpserver.MaxJSONBody)
	_, status, envelope := decodeBodyOverWire[T](t, body)
	return wireOutcome{err: err, envelope: envelope, status: status}
}

// Every refusal jsonx adds over encoding/json reaches a handler as
// httpserver's reason, and DecodeBody answers each with its 400.
func TestDecodeJSONInto_refusesWhatEncodingJSONRepairs(t *testing.T) {
	cases := []struct {
		decode func(t *testing.T, body string) wireOutcome
		name   string
		body   string
		want   httpserver.DecodeRefusalReason
	}{
		{decodeBoth[payload], "invalid UTF-8", "{\"name\":\"a\xffb\"}", httpserver.DecodeInvalidText},
		{decodeBoth[payload], "lone surrogate", `{"name":"a\ud800b"}`, httpserver.DecodeInvalidText},
		{decodeBoth[map[string]string], "invalid UTF-8 in a member name", "{\"a\xffb\":\"v\"}", httpserver.DecodeInvalidText},
		{decodeBoth[map[string]string], "lone surrogate in a member name", `{"a\udfffb":"v"}`, httpserver.DecodeInvalidText},
		{decodeBoth[payload], "struct field named twice in different case", `{"name":"a","Name":"b"}`, httpserver.DecodeRepeatedMember},
		{decodeBoth[map[string]string], "map key repeated", `{"a":"1","a":"2"}`, httpserver.DecodeRepeatedMember},
		{decodeBoth[[]int], "more than 100,000 elements", zeroArray(100_001), httpserver.DecodeOverLimit},
		{decodeBoth[any], "nesting deeper than 64", nestedArrays(65), httpserver.DecodeOverLimit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.decode(t, tc.body)
			if reasonOf(got.err) != tc.want {
				t.Errorf("DecodeJSONInto err = %v, want reason %v", got.err, tc.want)
			}
			if got.status != http.StatusBadRequest || got.envelope.Code != "bad_request" || got.envelope.Message != "bad body" {
				t.Errorf("DecodeBody answered %d %+v, want 400 bad_request %q", got.status, got.envelope, "bad body")
			}
		})
	}
}

// A noncharacter is valid Unicode that a server's own encoder writes, so both
// decoders admit it, raw or escaped, in a member name or a value, byte-exact.
func TestDecodeJSONInto_admitsNoncharacters(t *testing.T) {
	cases := []struct {
		want map[string]string
		name string
		body string
	}{
		{map[string]string{"k": "a\uFFFEb"}, "raw in a value", "{\"k\":\"a\uFFFEb\"}"},
		{map[string]string{"k": "a\U0010FFFFb"}, "raw past the BMP in a value", "{\"k\":\"a\U0010FFFFb\"}"},
		{map[string]string{"k": "a\uFDD0b"}, "escaped in a value", `{"k":"a\ufdd0b"}`},
		{map[string]string{"a\uFDEFb": "v"}, "raw in a member name", "{\"a\uFDEFb\":\"v\"}"},
		{map[string]string{"a\U0001FFFFb": "v"}, "escaped surrogate pair in a member name", `{"a\ud83f\udfffb":"v"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeOverWire[map[string]string](t, tc.body, httpserver.MaxJSONBody)
			if err != nil || !maps.Equal(got, tc.want) {
				t.Errorf("DecodeJSONInto = %q, %v; want %q, nil", got, err, tc.want)
			}
			got, status, envelope := decodeBodyOverWire[map[string]string](t, tc.body)
			if status != http.StatusNoContent || !maps.Equal(got, tc.want) {
				t.Errorf("DecodeBody answered %d %+v with %q, want 204 with %q", status, envelope, got, tc.want)
			}
		})
	}
}

// A malformed body is malformed, and a value of the wrong type keeps
// encoding/json's error inside its value_refused refusal.
func TestDecodeJSONInto_malformedAndWrongTypeReachTheCaller(t *testing.T) {
	if _, err := decodeOverWire[payload](t, `{"name":}`, httpserver.MaxJSONBody); reasonOf(err) != httpserver.DecodeMalformed {
		t.Errorf("malformed body: err = %v, want reason malformed", err)
	}
	if _, err := decodeOverWire[payload](t, `{"name":1}`, httpserver.MaxJSONBody); err == nil {
		t.Errorf("number into a string field: err = nil, want a *json.UnmarshalTypeError")
	} else if _, ok := errors.AsType[*json.UnmarshalTypeError](err); !ok {
		t.Errorf("number into a string field: err = %v (%T), want a *json.UnmarshalTypeError", err, err)
	}
}

// A number decoded into an any is a json.Number, exact past 2^53 and past
// float64's range.
func TestDecodeJSONInto_numberIntoAnyIsJSONNumber(t *testing.T) {
	got, err := decodeOverWire[map[string]any](t, `{"n":1,"exact":9007199254740993,"big":1e1000}`, httpserver.MaxJSONBody)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	want := map[string]any{"n": json.Number("1"), "exact": json.Number("9007199254740993"), "big": json.Number("1e1000")}
	if !maps.Equal(got, want) {
		t.Errorf("decoded %#v, want %#v", got, want)
	}
}

// The bounds refuse one past the limit, not at it.
func TestDecodeJSONInto_acceptsTheBoundsThemselves(t *testing.T) {
	if _, err := decodeOverWire[[]int](t, zeroArray(100_000), httpserver.MaxJSONBody); err != nil {
		t.Errorf("100,000 elements: err = %v, want nil", err)
	}
	if _, err := decodeOverWire[any](t, nestedArrays(64), httpserver.MaxJSONBody); err != nil {
		t.Errorf("depth 64: err = %v, want nil", err)
	}
}

// The cap's refusal stays the *http.MaxBytesError a caller maps to 413, not a
// jsonx bound error.
func TestDecodeJSONInto_overCapOverTheWireIsMaxBytesError(t *testing.T) {
	body := `{"name":"` + strings.Repeat("x", 64) + `"}`
	_, err := decodeOverWire[payload](t, body, 16)
	var tooLarge *http.MaxBytesError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("err = %v (%T), want a *http.MaxBytesError", err, err)
	}
	if tooLarge.Limit != 16 {
		t.Errorf("MaxBytesError.Limit = %d, want 16", tooLarge.Limit)
	}
	if _, status, _ := decodeBodyOverWire[payload](t, `{"name":"`+strings.Repeat("x", int(httpserver.MaxJSONBody))+`"}`); status != http.StatusBadRequest {
		t.Errorf("DecodeBody over MaxJSONBody answered %d, want 400", status)
	}
}

// A cap above jsonx's default document size is the only byte bound.
func TestDecodeJSONInto_capAboveJSONXDefaultDecodes(t *testing.T) {
	const capBytes = 9 << 20
	body := `{"name":"` + strings.Repeat("x", 8<<20) + `"}`
	got, err := decodeOverWire[payload](t, body, capBytes)
	if err != nil {
		t.Fatalf("err = %v, want nil under a %d-byte cap", err, capBytes)
	}
	if len(got.Name) != 8<<20 {
		t.Errorf("Name len = %d, want %d", len(got.Name), 8<<20)
	}
}

// Environment variable names are case-sensitive, so a map keeps keys that
// differ only in case.
func TestDecodeJSONInto_mapKeepsKeysDifferingInCase(t *testing.T) {
	got, err := decodeOverWire[map[string]string](t, `{"http_proxy":"http://a","HTTP_PROXY":"http://b"}`, httpserver.MaxJSONBody)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	want := map[string]string{"http_proxy": "http://a", "HTTP_PROXY": "http://b"}
	if !maps.Equal(got, want) {
		t.Errorf("decoded %v, want %v", got, want)
	}
}

func TestDecodeJSONInto_trailingDataOverTheWireIsTrailingData(t *testing.T) {
	for _, body := range []string{`{"name":"a"}{"name":"b"}`, `{"name":"a"} junk`, `{"name":"a"}]`} {
		if _, err := decodeOverWire[payload](t, body, httpserver.MaxJSONBody); reasonOf(err) != httpserver.DecodeTrailingData {
			t.Errorf("body %q: err = %v, want reason trailing_data", body, err)
		}
	}
}

func TestDecodeJSONInto_replacesOnSuccessLeavesUntouchedOnRefusal(t *testing.T) {
	type form struct {
		Name string `json:"name"`
		Mode string `json:"mode"`
	}
	decode := func(body string) (form, error) {
		v := form{Name: "before", Mode: "before"}
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		err := httpserver.DecodeJSONInto(httptest.NewRecorder(), req, &v, httpserver.MaxJSONBody)
		return v, err
	}
	if got, err := decode(`{"name":"after"}`); err != nil || got != (form{Name: "after"}) {
		t.Errorf("accepted body: got %+v, %v; want {Name:after Mode:} and nil", got, err)
	}
	if got, err := decode(`{"name":"after","name":"again"}`); err == nil || got != (form{Name: "before", Mode: "before"}) {
		t.Errorf("refused body: got %+v, %v; want the value untouched and an error", got, err)
	}
}

// An absent body stays distinguishable from a malformed one.
func TestDecodeJSONInto_absentBodyIsEOF(t *testing.T) {
	for _, body := range []string{"", " \n\t\r"} {
		if _, err := decodeOverWire[payload](t, body, httpserver.MaxJSONBody); !errors.Is(err, io.EOF) {
			t.Errorf("body %q: err = %v, want io.EOF", body, err)
		}
	}
}

// nested is a destination with a struct member, so a nested member can be
// unknown.
type nested struct {
	Inner payload `json:"inner"`
}

func TestDecodeJSONInto_refusesAnUnknownMember(t *testing.T) {
	cases := []struct {
		decode func(t *testing.T, body string) wireOutcome
		name   string
		body   string
	}{
		{decodeBoth[payload], "at the top level", `{"name":"a","intall":true}`},
		{decodeBoth[nested], "in a nested object", `{"inner":{"name":"a","nickname":"b"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.decode(t, tc.body)
			if reasonOf(got.err) != httpserver.DecodeUnknownMember {
				t.Errorf("DecodeJSONInto err = %v, want reason unknown_member", got.err)
			}
			if got.status != http.StatusBadRequest || got.envelope.Code != "bad_request" || got.envelope.Message != "bad body" {
				t.Errorf("DecodeBody answered %d %+v, want 400 bad_request %q", got.status, got.envelope, "bad body")
			}
		})
	}
}

// A struct field is matched case-insensitively, as encoding/json matches it.
func TestDecodeJSONInto_matchesAMemberInAnotherCase(t *testing.T) {
	got, err := decodeOverWire[payload](t, `{"NAME":"a"}`, httpserver.MaxJSONBody)
	if err != nil || got.Name != "a" {
		t.Errorf("DecodeJSONInto = %+v, %v; want {Name:a} and nil", got, err)
	}
}

func TestDecodeJSONInto_mapAndAnyAcceptEveryMember(t *testing.T) {
	const body = `{"anything":{"deeper":1}}`
	if _, err := decodeOverWire[map[string]any](t, body, httpserver.MaxJSONBody); err != nil {
		t.Errorf("into a map: err = %v, want nil", err)
	}
	if _, err := decodeOverWire[any](t, body, httpserver.MaxJSONBody); err != nil {
		t.Errorf("into an any: err = %v, want nil", err)
	}
}

func TestDecodeJSONInto_unknownMemberErrorCarriesNoRequestBytes(t *testing.T) {
	const marker = "MARKERabcdefghij"
	_, err := decodeOverWire[payload](t, `{"name":"a","`+marker+`":"`+marker+`"}`, httpserver.MaxJSONBody)
	if reasonOf(err) != httpserver.DecodeUnknownMember {
		t.Fatalf("DecodeJSONInto err = %v, want reason unknown_member", err)
	}
	for _, format := range []string{"%s", "%v", "%+v", "%#v"} {
		if text := fmt.Sprintf(format, err); strings.Contains(text, "MARKER") {
			t.Errorf("Sprintf(%q, err) = %q, carries the member name", format, text)
		}
	}
}

// A top-level null into a struct is no body, so a handler never runs on a
// zero value it did not ask for.
func TestDecodeJSONInto_topLevelNullIntoAStructIsEOF(t *testing.T) {
	if _, err := decodeOverWire[payload](t, " null\n", httpserver.MaxJSONBody); !errors.Is(err, io.EOF) {
		t.Errorf("into a struct: err = %v, want io.EOF", err)
	}
	if _, err := decodeOverWire[*payload](t, "null", httpserver.MaxJSONBody); !errors.Is(err, io.EOF) {
		t.Errorf("into a pointer to a struct: err = %v, want io.EOF", err)
	}
	_, nullStatus, nullEnvelope := decodeBodyOverWire[payload](t, "null")
	_, emptyStatus, emptyEnvelope := decodeBodyOverWire[payload](t, "")
	if nullStatus != emptyStatus || nullEnvelope.Code != emptyEnvelope.Code || nullEnvelope.Message != emptyEnvelope.Message {
		t.Errorf("DecodeBody answered null with %d %+v, want the empty body's %d %+v", nullStatus, nullEnvelope, emptyStatus, emptyEnvelope)
	}
}

// selfPointer is a pointer type that points at itself, so no pointer chain
// from it ends.
type selfPointer *selfPointer

func TestDecodeJSONInto_nullIntoAMapOrAnyOrNestedDecodes(t *testing.T) {
	if _, err := decodeOverWire[map[string]any](t, "null", httpserver.MaxJSONBody); err != nil {
		t.Errorf("top-level null into a map: err = %v, want nil", err)
	}
	if _, err := decodeOverWire[any](t, "null", httpserver.MaxJSONBody); err != nil {
		t.Errorf("top-level null into an any: err = %v, want nil", err)
	}
	if _, err := decodeOverWire[selfPointer](t, "null", httpserver.MaxJSONBody); err != nil {
		t.Errorf("top-level null into a pointer type that points at itself: err = %v, want nil", err)
	}
	if got, err := decodeOverWire[nested](t, `{"inner":null}`, httpserver.MaxJSONBody); err != nil || got != (nested{}) {
		t.Errorf("nested null: got %+v, %v; want the zero value and nil", got, err)
	}
	if _, status, _ := decodeBodyOverWire[nested](t, `{"inner":{"name":null}}`); status != http.StatusNoContent {
		t.Errorf("DecodeBody answered a nested null with %d, want the handler's 204", status)
	}
}

// LimitBody over the wire: the read fails with *http.MaxBytesError in every
// composition, while net/http closes the connection only when MaxBytesReader
// reached its own writer. A real server shows the close, which a recorder
// cannot.

// limitProbeResult is what one over-limit request looked like from both ends.
type limitProbeResult struct {
	status      int  // status the client received
	clientClose bool // client saw the response as connection-closing
	tooLarge    bool // the handler's read failed with *http.MaxBytesError
	reusedNext  bool // a following request rode the same connection
}

// runLimitBodyProbe serves one POST of bodyLen bytes through wrap under a
// maxBytes cap and reports what both ends observed. It runs in a synctest
// bubble over httptest.NewTestServer's in-memory network: a loopback socket
// never blocks durably, so the bubble's clock could not advance, and outside a
// bubble each httptest.Server.Close costs about 500 ms of real time. resp.Close
// and GotConnInfo.Reused still report the real transport outcome.
func runLimitBodyProbe(t *testing.T, wrap func(http.Handler) http.Handler, maxBytes int64, bodyLen int) limitProbeResult {
	t.Helper()

	var res limitProbeResult
	synctest.Test(t, func(t *testing.T) {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost { // the reuse probe below
				w.WriteHeader(http.StatusOK)
				return
			}
			httpserver.LimitBody(w, r, maxBytes)
			_, err := io.ReadAll(r.Body)
			tooLarge, isTooLarge := errors.AsType[*http.MaxBytesError](err)
			res.tooLarge = isTooLarge
			if isTooLarge && tooLarge.Limit != maxBytes {
				t.Errorf("MaxBytesError.Limit = %d, want the cap %d", tooLarge.Limit, maxBytes)
			}
			if err != nil && !isTooLarge {
				t.Errorf("read err = %v (%T), want nil or *http.MaxBytesError", err, err)
			}
			if isTooLarge {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			w.WriteHeader(http.StatusOK)
		})

		srv := httptest.NewTestServer(t, wrap(h))
		client := srv.Client()

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader(strings.Repeat("z", bodyLen)))
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		res.status, res.clientClose = resp.StatusCode, resp.Close
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()

		// Whether the connection survived is the effect that actually matters (a
		// closed connection is what stops a sender from streaming more), so observe
		// it directly rather than trusting the header alone.
		next, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatalf("build reuse probe: %v", err)
		}
		next = next.WithContext(httptrace.WithClientTrace(next.Context(), &httptrace.ClientTrace{
			GotConn: func(i httptrace.GotConnInfo) { res.reusedNext = i.Reused },
		}))
		resp2, err := client.Do(next)
		if err != nil {
			t.Fatalf("reuse probe: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp2.Body)
		resp2.Body.Close()
	})
	return res
}

// A bare handler: the MaxBytesReader gets net/http's own writer, so the
// too-large signal lands and the connection is closed after the reply.
func TestLimitBody_overLimitClosesConnection_bareWriter(t *testing.T) {
	res := runLimitBodyProbe(t, func(h http.Handler) http.Handler { return h }, 8, 128)
	if !res.tooLarge {
		t.Error("read did not fail with *http.MaxBytesError")
	}
	if !res.clientClose {
		t.Error("resp.Close = false, want true: the over-limit read must close the connection on a bare writer")
	}
	if res.reusedNext {
		t.Error("the connection was reused after an over-limit read")
	}
}

// The real-world composition, and the case this whole contract exists for:
// behind Logging (a StatusRecorder) and Recoverer (another one), the close used
// to be silently lost because MaxBytesReader only signals net/http's own
// writer. LimitBody's Unwrap walk restores it.
func TestLimitBody_overLimitClosesConnection_behindWebhttpMiddleware(t *testing.T) {
	stacks := map[string]func(http.Handler) http.Handler{
		"Logging": func(h http.Handler) http.Handler {
			return httpserver.Chain(h, httpserver.Logging(httpserver.WithLogger(discardLogger())))
		},
		"Recoverer": func(h http.Handler) http.Handler {
			return httpserver.Chain(h, httpserver.Recoverer(httpserver.WithRecoverLogger(discardLogger())))
		},
		"SecurityHeaders": func(h http.Handler) http.Handler {
			return httpserver.Chain(h, httpserver.SecurityHeaders())
		},
		"fullStack": func(h http.Handler) http.Handler {
			return httpserver.Chain(h,
				httpserver.Logging(httpserver.WithLogger(discardLogger())),
				httpserver.Recoverer(httpserver.WithRecoverLogger(discardLogger())),
				httpserver.SecurityHeaders(),
			)
		},
		// A chain deeper than any real stack: the walk is a walk, not one hop.
		"nestedUnwrappableWrappers": func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for range 6 {
					w = &unwrappableWriter{ResponseWriter: w}
				}
				h.ServeHTTP(w, r)
			})
		},
	}
	for name, wrap := range stacks {
		t.Run(name, func(t *testing.T) {
			res := runLimitBodyProbe(t, wrap, 8, 128)
			if !res.tooLarge {
				t.Error("read did not fail with *http.MaxBytesError")
			}
			if !res.clientClose {
				t.Error("resp.Close = false, want true: the too-large signal must survive an unwrappable writer chain")
			}
			if res.reusedNext {
				t.Error("the connection was reused after an over-limit read")
			}
			if res.status != http.StatusRequestEntityTooLarge {
				t.Errorf("status = %d, want 413 (the handler's own answer must still reach the client)", res.status)
			}
		})
	}
}

// The honest ceiling, documented on LimitBody and pinned here so it cannot be
// mistaken for a bug: a wrapper that does not implement Unwrap hides net/http's
// writer, and neither LimitBody nor any other third-party code can deliver the
// signal through it. The typed read error still arrives — which is why the
// caller-side errors.As check is the contract and the close is not.
func TestLimitBody_overLimitCannotCloseThroughOpaqueWrapper(t *testing.T) {
	wraps := map[string]func(http.Handler) http.Handler{
		"noUnwrapMethod": func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(&opaqueWriter{ResponseWriter: w}, r)
			})
		},
		// http.TimeoutHandler's buffering writer is not unwrappable either, so
		// RouteTimeout is the one httpserver composition that loses the close.
		"RouteTimeout": func(h http.Handler) http.Handler {
			return httpserver.RouteTimeout(h, time.Minute, "")
		},
	}
	for name, wrap := range wraps {
		t.Run(name, func(t *testing.T) {
			res := runLimitBodyProbe(t, wrap, 8, 128)
			if !res.tooLarge {
				t.Error("read did not fail with *http.MaxBytesError: the typed error must arrive in every composition")
			}
			if res.clientClose {
				t.Error("resp.Close = true: unexpected close — if net/http can now be signalled through an opaque wrapper, LimitBody's documented limitation is stale")
			}
			if res.status != http.StatusRequestEntityTooLarge {
				t.Errorf("status = %d, want 413", res.status)
			}
		})
	}
}

// A body within the cap is untouched: no error, no close, connection reusable.
func TestLimitBody_underLimitLeavesConnectionReusable(t *testing.T) {
	res := runLimitBodyProbe(t, func(h http.Handler) http.Handler {
		return httpserver.Chain(h, httpserver.Logging(httpserver.WithLogger(discardLogger())))
	}, 1024, 128)
	if res.tooLarge {
		t.Error("a body within the cap reported *http.MaxBytesError")
	}
	if res.status != http.StatusOK {
		t.Errorf("status = %d, want 200", res.status)
	}
	if res.clientClose {
		t.Error("resp.Close = true: a request within the cap must not close the connection")
	}
	if !res.reusedNext {
		t.Error("the connection was not reused after a within-cap request")
	}
}

// Unwrapping serves the too-large signal ONLY: the recorder the handler writes
// through is untouched, so Logging still reports the handler's real status.
func TestLimitBody_overLimitStillRecordsStatusForLogging(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &captureHandler{}
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpserver.LimitBody(w, r, 8)
			_, err := io.ReadAll(r.Body)
			if _, isTooLarge := errors.AsType[*http.MaxBytesError](err); !isTooLarge {
				t.Errorf("read err = %v, want *http.MaxBytesError", err)
			}
			httpserver.WriteError(w, r, http.StatusRequestEntityTooLarge, "too_large", "request body too large")
		})
		srv := httptest.NewTestServer(t, httpserver.Chain(h, httpserver.Logging(httpserver.WithLogger(slog.New(logs)))))
		// Client() before srv.URL is read, not a style choice: on the in-memory
		// network URL is "" until the first Client/Start/StartTLS call
		// populates it (with "http://example.com"), so the common
		// build-request-from-URL-then-Do order silently yields
		// `unsupported protocol scheme ""`.
		client := srv.Client()

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader(strings.Repeat("z", 128)))
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()

		recs := logs.snapshot()
		if len(recs) != 1 {
			t.Fatalf("captured %d access lines, want 1", len(recs))
		}
		if got := attrsOf(recs[0])["status"]; got != int64(http.StatusRequestEntityTooLarge) {
			t.Errorf("logged status = %v, want %d: the StatusRecorder must still observe the handler's writes", got, http.StatusRequestEntityTooLarge)
		}
	})
}

// A wrapper whose Unwrap never terminates (returns itself), and one that returns
// nil, must both leave LimitBody working: the walk is bounded, and a nil inner
// writer keeps the last real one.
func TestLimitBody_degenerateUnwrapChains(t *testing.T) {
	wraps := map[string]func(http.ResponseWriter) http.ResponseWriter{
		"selfUnwrapping": func(w http.ResponseWriter) http.ResponseWriter {
			return &selfUnwrappingWriter{ResponseWriter: w}
		},
		"nilUnwrapping": func(w http.ResponseWriter) http.ResponseWriter {
			return &nilUnwrappingWriter{ResponseWriter: w}
		},
	}
	for name, wrap := range wraps {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("z", 128)))
			httpserver.LimitBody(wrap(rr), req, 8) // must return, not spin
			n, err := io.Copy(io.Discard, req.Body)
			if _, isTooLarge := errors.AsType[*http.MaxBytesError](err); !isTooLarge {
				t.Fatalf("read err = %v (%T), want *http.MaxBytesError", err, err)
			}
			if n != 8 {
				t.Errorf("read %d bytes, want the 8-byte cap", n)
			}
		})
	}
}
