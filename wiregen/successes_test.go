package wiregen_test

import (
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
)

// responseStatuses returns the sorted success response keys of e's
// operation at method and path in the document of a registry holding e
// alone.
func responseStatuses(t *testing.T, e httpwire.Endpoint, method, path string) []string {
	t.Helper()
	r := newEndpointRegistry(t, e)
	responses, ok := operation(t, mustGen(t, r.openapiFile), method, path)["responses"].(map[string]any)
	if !ok {
		t.Fatalf("%s %s has no responses object", method, path)
	}
	var out []string
	for _, st := range slices.Sorted(maps.Keys(responses)) {
		if st < "400" {
			out = append(out, st)
		}
	}
	return out
}

// TestStreamPrimaryStatusIsOnly200: an EventSource reads a stream only from
// a 200 answer (https://html.spec.whatwg.org/multipage/server-sent-events.html),
// so an event-stream endpoint's first success is 200 and its only other one
// a bodiless 204.
func TestStreamPrimaryStatusIsOnly200(t *testing.T) {
	stream := func(status int, later ...httpwire.Success) httpwire.Endpoint {
		return httpwire.Endpoint{Name: "feed", Method: "GET", Path: "/api/feed", Kind: httpwire.Stream, Status: status, Successes: later}
	}
	for _, st := range []int{201, 202, 206} {
		t.Run("primary "+strconv.Itoa(st), func(t *testing.T) {
			requireGenerateError(t, newEndpointRegistry(t, stream(st)), "endpoint feed", strconv.Itoa(st), "200")
		})
	}
	t.Run("primary 201 before a 200", func(t *testing.T) {
		requireGenerateError(t, newEndpointRegistry(t, stream(201, httpwire.Success{Status: 200})), "endpoint feed", "201", "200")
	})
	for _, tc := range []struct {
		name string
		e    httpwire.Endpoint
		want []string
	}{
		{"no successes", stream(0), []string{"200"}},
		{"an explicit 200", stream(200), []string{"200"}},
		{"200 then 204", stream(200, httpwire.Success{Status: 204}), []string{"200", "204"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := responseStatuses(t, tc.e, "get", "/api/feed"); !slices.Equal(got, tc.want) {
				t.Errorf("responses = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSuccessesFirstIsPrimary: the first of Successes is the primary, written
// to the document and tried first by the decode switch; with no Successes,
// or a zero first Status, the kind's default stands.
func TestSuccessesFirstIsPrimary(t *testing.T) {
	item, job := typ[client.Item](), typ[client.Job]()
	register := httpwire.Endpoint{
		Name: "register", Method: "POST", Path: "/api/register", Status: 201, Response: job,
		Successes: []httpwire.Success{{Status: 200, Response: job}},
	}
	t.Run("both statuses in the document", func(t *testing.T) {
		if got := responseStatuses(t, register, "post", "/api/register"); !slices.Equal(got, []string{"200", "201"}) {
			t.Errorf("responses = %v, want [200 201]", got)
		}
	})
	t.Run("the decode switch tries the primary first", func(t *testing.T) {
		out := mustGen(t, newEndpointRegistry(t, register).clientFile)
		want := "    switch (status) {\n" +
			"      case 201:\n        return decodeJob(v);\n" +
			"      case 200:\n        return decodeJob(v);\n"
		if !strings.Contains(out, want) {
			t.Errorf("client missing %q:\n%s", want, out)
		}
	})
	for _, tc := range []struct {
		name, method, path string
		e                  httpwire.Endpoint
		want               []string
	}{
		{
			"no successes and no body answers 204", "delete", "/api/item",
			httpwire.Endpoint{Name: "deleteItem", Method: "DELETE", Path: "/api/item"},
			[]string{"204"},
		},
		{
			"a zero first status with a body is 200", "get", "/api/item",
			httpwire.Endpoint{Name: "getItem", Method: "GET", Path: "/api/item", Response: item},
			[]string{"200"},
		},
		{
			"a zero first status with no body is 204", "post", "/api/touch",
			httpwire.Endpoint{Name: "touch", Method: "POST", Path: "/api/touch", Successes: []httpwire.Success{{Status: 200, Response: item}}},
			[]string{"200", "204"},
		},
		{
			"a zero first status on a redirect is 302", "get", "/api/cb",
			httpwire.Endpoint{Name: "callback", Method: "GET", Path: "/api/cb", Kind: httpwire.Redirect, Successes: []httpwire.Success{{Status: 303}}},
			[]string{"302", "303"},
		},
		{
			"no successes on a raw endpoint is 200", "get", "/api/thumb",
			httpwire.Endpoint{Name: "thumb", Method: "GET", Path: "/api/thumb", Kind: httpwire.Raw, ContentTypes: []string{"image/png"}},
			[]string{"200"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := responseStatuses(t, tc.e, tc.method, tc.path); !slices.Equal(got, tc.want) {
				t.Errorf("responses = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSuccessesRefusals: every entry after the first states a status no
// other entry has, a 204 has no body, a raw or stream endpoint's later entry
// is a bodiless 204, and a redirect's entries are redirects.
func TestSuccessesRefusals(t *testing.T) {
	item, items := typ[client.Item](), typ[[]client.Item]()
	row := func(kind httpwire.Kind, status int, resp reflect.Type, later ...httpwire.Success) httpwire.Endpoint {
		e := httpwire.Endpoint{Name: "x", Method: "GET", Path: "/api/x", Kind: kind, Status: status, Response: resp, Successes: later}
		switch kind {
		case httpwire.JSON:
			e.Method = "POST"
		case httpwire.Raw:
			e.ContentTypes = []string{"text/vtt"}
		}
		return e
	}
	jsonEP := func(status int, resp reflect.Type, later ...httpwire.Success) httpwire.Endpoint {
		return row(httpwire.JSON, status, resp, later...)
	}
	raw := func(status int, resp reflect.Type, later ...httpwire.Success) httpwire.Endpoint {
		return row(httpwire.Raw, status, resp, later...)
	}
	stream := func(status int, resp reflect.Type, later ...httpwire.Success) httpwire.Endpoint {
		return row(httpwire.Stream, status, resp, later...)
	}
	redirect := func(status int, resp reflect.Type, later ...httpwire.Success) httpwire.Endpoint {
		return row(httpwire.Redirect, status, resp, later...)
	}
	for _, tc := range []struct {
		name  string
		e     httpwire.Endpoint
		wants []string
	}{
		{"a later entry with no status", jsonEP(0, item, httpwire.Success{Response: item}), []string{"endpoint x", "success 2 has no Status"}},
		{"a later entry with no status and no body", jsonEP(0, item, httpwire.Success{}), []string{"endpoint x", "success 2 has no Status"}},
		{"two entries of one status", jsonEP(201, item, httpwire.Success{Status: 201, Response: item}), []string{"endpoint x", "201 twice"}},
		{"a later entry repeating the defaulted primary", jsonEP(0, item, httpwire.Success{Status: 200, Response: item}), []string{"endpoint x", "200 twice"}},
		{"a later entry repeating the defaulted bodiless primary", jsonEP(0, nil, httpwire.Success{Status: 204}), []string{"endpoint x", "204 twice"}},
		{"a later entry repeating the defaulted redirect", redirect(0, nil, httpwire.Success{Status: 302}), []string{"endpoint x", "302 twice"}},
		{"a body on a primary 204", jsonEP(204, item), []string{"endpoint x", "a 204 has no body"}},
		{"a body on a later 204", jsonEP(0, item, httpwire.Success{Status: 204, Response: item}), []string{"endpoint x", "a 204 has no body"}},
		{"no body on a later 201", jsonEP(0, item, httpwire.Success{Status: 201}), []string{"endpoint x", "success 201 has no Response", "only a 204 or a 202 has no body"}},
		{"no body on a primary 200", jsonEP(200, nil), []string{"endpoint x", "success 200 has no Response"}},
		{"a body on a raw extra", raw(0, nil, httpwire.Success{Status: 204, Response: item}), []string{"endpoint x", "kind raw", "cannot set Response or Array"}},
		{"a body on a raw primary", raw(0, item), []string{"endpoint x", "kind raw", "cannot set Response or Array"}},
		{"an array on a raw extra", raw(0, nil, httpwire.Success{Status: 204, Response: items}), []string{"endpoint x", "kind raw", "cannot set Response or Array"}},
		{"a body on a stream extra", stream(0, nil, httpwire.Success{Status: 204, Response: item}), []string{"endpoint x", "kind event-stream", "cannot set Response or Array"}},
		{"an array on a stream primary", stream(0, items), []string{"endpoint x", "kind event-stream", "cannot set Response or Array"}},
		{"a raw extra other than 204", raw(0, nil, httpwire.Success{Status: 206}), []string{"endpoint x", "only success after the first is a 204", "206"}},
		{"a stream extra other than 204", stream(0, nil, httpwire.Success{Status: 201}), []string{"endpoint x", "only success after the first is a 204", "201"}},
		{"a raw primary 204", raw(204, nil), []string{"endpoint x", "204"}},
		{"a non-redirect extra on a redirect", redirect(303, nil, httpwire.Success{Status: 200}), []string{"endpoint x", "success status 200, which is not a redirect"}},
		{"a non-redirect primary on a redirect", redirect(200, nil), []string{"endpoint x", "success status 200, which is not a redirect"}},
		{"a 304 on a redirect", redirect(303, nil, httpwire.Success{Status: 304}), []string{"endpoint x", "success status 304, which is not a redirect"}},
		{"a body on a redirect", redirect(303, item), []string{"endpoint x", "kind redirect", "cannot set Response or Array"}},
		{"a 3xx on json", jsonEP(0, item, httpwire.Success{Status: 302, Response: item}), []string{"endpoint x", "success status 302, which is not a 2xx other than 205"}},
		{"a 3xx primary on json", jsonEP(302, item), []string{"endpoint x", "success status 302, which is not a 2xx other than 205"}},
		{"a 3xx on raw", raw(0, nil, httpwire.Success{Status: 302}), []string{"endpoint x", "success status 302, which is not a 2xx other than 205"}},
		{"a 4xx primary on json", jsonEP(404, item), []string{"endpoint x", "success status 404, which is not a 2xx other than 205"}},
		{"a 205 on json", jsonEP(205, nil), []string{"endpoint x", "success status 205, which is not a 2xx other than 205"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireGenerateError(t, newEndpointRegistry(t, tc.e), tc.wants...)
		})
	}
}

// TestBodilessAccepted: a JSON row may answer a 202 with no body for work
// not done when it answers (RFC 9110 section 15.3.3), as httpwire's Derive
// allows. The document's 202 has no content and the client reads it as a
// none answer, as it reads a 204; a 200 with no body is still refused.
func TestBodilessAccepted(t *testing.T) {
	e := httpwire.Endpoint{Name: "exports.start", Method: "POST", Path: "/api/exports", Status: 202}
	if got := responseStatuses(t, e, "post", "/api/exports"); !slices.Equal(got, []string{"202"}) {
		t.Fatalf("responses = %v, want [202]", got)
	}
	r := newEndpointRegistry(t, e)
	resp := operation(t, mustGen(t, r.openapiFile), "post", "/api/exports")["responses"].(map[string]any)["202"].(map[string]any)
	if _, has := resp["content"]; has {
		t.Errorf("202 = %v, want no content", resp)
	}
	if client := mustGen(t, r.clientFile); !strings.Contains(client, `answers: { 202: { body: "none" } }`) {
		t.Errorf("the client does not read the 202 as a none answer:\n%s", client)
	}
	later := httpwire.Endpoint{Name: "exports.run", Method: "POST", Path: "/api/runs", Response: typ[client.Item](), Successes: []httpwire.Success{{Status: 202}}}
	if got := responseStatuses(t, later, "post", "/api/runs"); !slices.Equal(got, []string{"200", "202"}) {
		t.Errorf("responses = %v, want [200 202]", got)
	}
}
