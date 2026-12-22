package wiregen_test

import (
	"maps"
	"slices"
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

// TestStreamStatuses: an event-stream endpoint answers 200, which is the
// one status an EventSource reads a stream from
// (https://html.spec.whatwg.org/multipage/server-sent-events.html), and
// may also declare a bodiless 204.
func TestStreamStatuses(t *testing.T) {
	stream := func(status int, later ...httpwire.Success) httpwire.Endpoint {
		return httpwire.Endpoint{Name: "events.feed", Method: "GET", Path: "/api/feed", Kind: httpwire.Stream, Status: status, Successes: later}
	}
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
		Name: "users.register", Method: "POST", Path: "/api/register", Status: 201, Response: job,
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
			httpwire.Endpoint{Name: "items.delete", Method: "DELETE", Path: "/api/item"},
			[]string{"204"},
		},
		{
			"a zero first status with a body is 200", "get", "/api/item",
			httpwire.Endpoint{Name: "items.get", Method: "GET", Path: "/api/item", Response: item},
			[]string{"200"},
		},
		{
			"a zero first status with no body is 204", "post", "/api/touch",
			httpwire.Endpoint{Name: "items.touch", Method: "POST", Path: "/api/touch", Successes: []httpwire.Success{{Status: 200, Response: item}}},
			[]string{"200", "204"},
		},
		{
			"a zero first status on a redirect is 302", "get", "/api/auth/callback",
			httpwire.Endpoint{Name: "auth.callback", Method: "GET", Path: "/api/auth/callback", Kind: httpwire.Redirect, Successes: []httpwire.Success{{Status: 303}}},
			[]string{"302", "303"},
		},
		{
			"no successes on a raw endpoint is 200", "get", "/api/thumb",
			httpwire.Endpoint{Name: "items.thumb", Method: "GET", Path: "/api/thumb", Kind: httpwire.Raw, ContentTypes: []string{"image/png"}},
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

// TestBodilessAccepted: a JSON row may answer a 202 with no body for work
// not done when it answers (RFC 9110 section 15.3.3), as httpwire's Derive
// allows. The document's 202 has no content and the client reads it as a
// none answer, as it reads a 204.
func TestBodilessAccepted(t *testing.T) {
	e := httpwire.Endpoint{Name: "exports.begin", Method: "POST", Path: "/api/exports/begin", Status: 202}
	if got := responseStatuses(t, e, "post", "/api/exports/begin"); !slices.Equal(got, []string{"202"}) {
		t.Fatalf("responses = %v, want [202]", got)
	}
	r := newEndpointRegistry(t, e)
	resp := operation(t, mustGen(t, r.openapiFile), "post", "/api/exports/begin")["responses"].(map[string]any)["202"].(map[string]any)
	if _, has := resp["content"]; has {
		t.Errorf("202 = %v, want no content", resp)
	}
	if client := mustGen(t, r.clientFile); !strings.Contains(client, `answers: { 202: { body: "none" } }`) {
		t.Errorf("the client does not read the 202 as a none answer:\n%s", client)
	}
	later := httpwire.Endpoint{Name: "exports.run", Method: "POST", Path: "/api/exports/run", Response: typ[client.Item](), Successes: []httpwire.Success{{Status: 202}}}
	if got := responseStatuses(t, later, "post", "/api/exports/run"); !slices.Equal(got, []string{"200", "202"}) {
		t.Errorf("responses = %v, want [200 202]", got)
	}
}
