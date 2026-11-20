package wiregen_test

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
)

// responseStatuses returns the sorted response keys of e's operation at
// method and path in the document of a registry holding e alone.
func responseStatuses(t *testing.T, e wiregen.Endpoint, method, path string) []string {
	t.Helper()
	r := newEndpointRegistry(e)
	r.OpenAPI = wiregen.OpenAPIInfo{Title: "Fixture API", Version: "0"}
	responses, ok := operation(t, mustGen(t, r.openapiFile), method, path)["responses"].(map[string]any)
	if !ok {
		t.Fatalf("%s %s has no responses object", method, path)
	}
	return slices.Sorted(maps.Keys(responses))
}

// TestStreamPrimaryStatusIsOnly200: an EventSource reads a stream only from
// a 200 answer (https://html.spec.whatwg.org/multipage/server-sent-events.html),
// so an event-stream endpoint's first success is 200 and its only other one
// a bodiless 204.
func TestStreamPrimaryStatusIsOnly200(t *testing.T) {
	stream := func(successes ...wiregen.Success) wiregen.Endpoint {
		return wiregen.Endpoint{Name: "feed", Method: "GET", Path: "/api/feed", Kind: wiregen.KindEventStream, Successes: successes}
	}
	for _, st := range []int{201, 202, 206} {
		t.Run("primary "+strconv.Itoa(st), func(t *testing.T) {
			requireGenerateError(t, newEndpointRegistry(stream(wiregen.Success{Status: st})), "endpoint feed", strconv.Itoa(st), "200")
		})
	}
	t.Run("primary 201 before a 200", func(t *testing.T) {
		requireGenerateError(t, newEndpointRegistry(stream(wiregen.Success{Status: 201}, wiregen.Success{Status: 200})), "endpoint feed", "201", "200")
	})
	for _, tc := range []struct {
		name string
		e    wiregen.Endpoint
		want []string
	}{
		{"no successes", stream(), []string{"200"}},
		{"an explicit 200", stream(wiregen.Success{Status: 200}), []string{"200"}},
		{"200 then 204", stream(wiregen.Success{Status: 200}, wiregen.Success{Status: 204}), []string{"200", "204"}},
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
	item := wiregen.TypeRef[client.Item]()
	job := wiregen.TypeRef[client.Job]()
	register := wiregen.Endpoint{
		Name: "register", Method: "POST", Path: "/api/register", Kind: wiregen.KindJSON,
		Successes: []wiregen.Success{{Status: 201, Response: job}, {Status: 200, Response: job}},
	}
	t.Run("both statuses in the document", func(t *testing.T) {
		if got := responseStatuses(t, register, "post", "/api/register"); !slices.Equal(got, []string{"200", "201"}) {
			t.Errorf("responses = %v, want [200 201]", got)
		}
	})
	t.Run("the decode switch tries the primary first", func(t *testing.T) {
		out := mustGen(t, newEndpointRegistry(register).clientFile)
		want := "    switch (status) {\n" +
			"      case 201:\n        return decodeJob(v);\n" +
			"      case 200:\n        return decodeJob(v);\n"
		if !strings.Contains(out, want) {
			t.Errorf("client missing %q:\n%s", want, out)
		}
	})
	for _, tc := range []struct {
		name, method, path string
		e                  wiregen.Endpoint
		want               []string
	}{
		{
			"no successes and no body answers 204", "delete", "/api/item",
			wiregen.Endpoint{Name: "deleteItem", Method: "DELETE", Path: "/api/item", Kind: wiregen.KindJSON},
			[]string{"204"},
		},
		{
			"a zero first status with a body is 200", "get", "/api/item",
			wiregen.Endpoint{Name: "getItem", Method: "GET", Path: "/api/item", Kind: wiregen.KindJSON, Successes: []wiregen.Success{{Response: item}}},
			[]string{"200"},
		},
		{
			"a zero first status with no body is 204", "post", "/api/touch",
			wiregen.Endpoint{Name: "touch", Method: "POST", Path: "/api/touch", Kind: wiregen.KindJSON, Successes: []wiregen.Success{{}, {Status: 200, Response: item}}},
			[]string{"200", "204"},
		},
		{
			"a zero first status on a redirect is 302", "get", "/api/cb",
			wiregen.Endpoint{Name: "callback", Method: "GET", Path: "/api/cb", Kind: wiregen.KindRedirect, Successes: []wiregen.Success{{}, {Status: 303}}},
			[]string{"302", "303"},
		},
		{
			"no successes on a raw endpoint is 200", "get", "/api/thumb",
			wiregen.Endpoint{Name: "thumb", Method: "GET", Path: "/api/thumb", Kind: wiregen.KindRaw, ContentTypes: []string{"image/png"}},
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
	item := wiregen.TypeRef[client.Item]()
	jsonEP := func(successes ...wiregen.Success) wiregen.Endpoint {
		return wiregen.Endpoint{Name: "x", Method: "POST", Path: "/api/x", Kind: wiregen.KindJSON, Successes: successes}
	}
	raw := func(successes ...wiregen.Success) wiregen.Endpoint {
		return wiregen.Endpoint{Name: "x", Method: "GET", Path: "/api/x", Kind: wiregen.KindRaw, ContentTypes: []string{"text/vtt"}, Successes: successes}
	}
	stream := func(successes ...wiregen.Success) wiregen.Endpoint {
		return wiregen.Endpoint{Name: "x", Method: "GET", Path: "/api/x", Kind: wiregen.KindEventStream, Successes: successes}
	}
	redirect := func(successes ...wiregen.Success) wiregen.Endpoint {
		return wiregen.Endpoint{Name: "x", Method: "GET", Path: "/api/x", Kind: wiregen.KindRedirect, Successes: successes}
	}
	for _, tc := range []struct {
		name  string
		e     wiregen.Endpoint
		wants []string
	}{
		{"a later entry with no status", jsonEP(wiregen.Success{Response: item}, wiregen.Success{Response: item}), []string{"endpoint x", "success 2 has no Status"}},
		{"a later entry with no status and no body", jsonEP(wiregen.Success{Response: item}, wiregen.Success{}), []string{"endpoint x", "success 2 has no Status"}},
		{"two entries of one status", jsonEP(wiregen.Success{Status: 201, Response: item}, wiregen.Success{Status: 201, Response: item}), []string{"endpoint x", "201 twice"}},
		{"a later entry repeating the defaulted primary", jsonEP(wiregen.Success{Response: item}, wiregen.Success{Status: 200, Response: item}), []string{"endpoint x", "200 twice"}},
		{"a later entry repeating the defaulted bodiless primary", jsonEP(wiregen.Success{}, wiregen.Success{Status: 204}), []string{"endpoint x", "204 twice"}},
		{"a later entry repeating the defaulted redirect", redirect(wiregen.Success{}, wiregen.Success{Status: 302}), []string{"endpoint x", "302 twice"}},
		{"a body on a primary 204", jsonEP(wiregen.Success{Status: 204, Response: item}), []string{"endpoint x", "a 204 has no body"}},
		{"a body on a later 204", jsonEP(wiregen.Success{Response: item}, wiregen.Success{Status: 204, Response: item}), []string{"endpoint x", "a 204 has no body"}},
		{"no body on a later 201", jsonEP(wiregen.Success{Response: item}, wiregen.Success{Status: 201}), []string{"endpoint x", "success 201 has no Response"}},
		{"no body on a primary 200", jsonEP(wiregen.Success{Status: 200}), []string{"endpoint x", "success 200 has no Response"}},
		{"array without a response", jsonEP(wiregen.Success{Response: item}, wiregen.Success{Status: 201, Array: true}), []string{"endpoint x", "Array without a Response"}},
		{"a body on a raw extra", raw(wiregen.Success{}, wiregen.Success{Status: 204, Response: item}), []string{"endpoint x", "kind raw", "cannot set Response or Array"}},
		{"a body on a raw primary", raw(wiregen.Success{Response: item}), []string{"endpoint x", "kind raw", "cannot set Response or Array"}},
		{"an array on a raw extra", raw(wiregen.Success{}, wiregen.Success{Status: 204, Array: true}), []string{"endpoint x", "kind raw", "cannot set Response or Array"}},
		{"a body on a stream extra", stream(wiregen.Success{}, wiregen.Success{Status: 204, Response: item}), []string{"endpoint x", "kind event-stream", "cannot set Response or Array"}},
		{"an array on a stream primary", stream(wiregen.Success{Array: true}), []string{"endpoint x", "kind event-stream", "cannot set Response or Array"}},
		{"a raw extra other than 204", raw(wiregen.Success{}, wiregen.Success{Status: 206}), []string{"endpoint x", "only success after the first is a 204", "206"}},
		{"a stream extra other than 204", stream(wiregen.Success{}, wiregen.Success{Status: 201}), []string{"endpoint x", "only success after the first is a 204", "201"}},
		{"a raw primary 204", raw(wiregen.Success{Status: 204}), []string{"endpoint x", "204"}},
		{"a non-redirect extra on a redirect", redirect(wiregen.Success{Status: 303}, wiregen.Success{Status: 200}), []string{"endpoint x", "success status 200, which is not a redirect"}},
		{"a non-redirect primary on a redirect", redirect(wiregen.Success{Status: 200}), []string{"endpoint x", "success status 200, which is not a redirect"}},
		{"a 304 on a redirect", redirect(wiregen.Success{Status: 303}, wiregen.Success{Status: 304}), []string{"endpoint x", "success status 304, which is not a redirect"}},
		{"a body on a redirect", redirect(wiregen.Success{Status: 303, Response: item}), []string{"endpoint x", "kind redirect", "cannot set Response or Array"}},
		{"a 3xx on json", jsonEP(wiregen.Success{Response: item}, wiregen.Success{Status: 302, Response: item}), []string{"endpoint x", "success status 302, which is not a 2xx other than 205"}},
		{"a 3xx primary on json", jsonEP(wiregen.Success{Status: 302, Response: item}), []string{"endpoint x", "success status 302, which is not a 2xx other than 205"}},
		{"a 3xx on raw", raw(wiregen.Success{}, wiregen.Success{Status: 302}), []string{"endpoint x", "success status 302, which is not a 2xx other than 205"}},
		{"a 4xx primary on json", jsonEP(wiregen.Success{Status: 404, Response: item}), []string{"endpoint x", "success status 404, which is not a 2xx other than 205"}},
		{"a 205 on json", jsonEP(wiregen.Success{Status: 205}), []string{"endpoint x", "success status 205, which is not a 2xx other than 205"}},
		{"an unregistered later type", jsonEP(wiregen.Success{Response: item}, wiregen.Success{Status: 201, Response: wiregen.Type{PkgPath: "github.com/cplieger/go/wiregen/v3/testdata/client", Name: "Nope"}}), []string{"endpoint x success 201 Response type", "Nope is not found in its package"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireGenerateError(t, newEndpointRegistry(tc.e), tc.wants...)
		})
	}
}
