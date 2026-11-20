package wiregen_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
)

// A raw endpoint may answer any of several media types, which httpwire.New
// matches one to one with its primary response's content entries.

func rawEndpoint(types ...string) wiregen.Endpoint {
	return wiregen.Endpoint{Name: "files.read", Method: "GET", Path: "/api/file", Kind: wiregen.KindRaw, ContentTypes: types}
}

func TestRawContentTypes(t *testing.T) {
	types := []string{"image/png", "image/jpeg"}
	r := newEndpointRegistry(rawEndpoint(types...))
	r.OpenAPI = wiregen.OpenAPIInfo{Title: "T", Version: "1"}
	t.Run("one content entry per type", func(t *testing.T) {
		doc := decodeDoc(t, mustGen(t, r.openapiFile))
		content := obj(obj(obj(obj(obj(obj(doc["paths"])["/api/file"])["get"])["responses"])["200"])["content"])
		if got, want := slices.Sorted(maps.Keys(content)), slices.Sorted(slices.Values(types)); !slices.Equal(got, want) {
			t.Errorf("200 content = %v, want %v", got, want)
		}
	})
	t.Run("the descriptor lists every type", func(t *testing.T) {
		if client := mustGen(t, r.clientFile); !strings.Contains(client, `  contentTypes: ["image/png", "image/jpeg"],`+"\n") {
			t.Errorf("the descriptor lists no contentTypes [image/png, image/jpeg]:\n%s", client)
		}
	})
}

func TestRawContentTypesRefused(t *testing.T) {
	for _, c := range []struct {
		name  string
		types []string
		want  string
	}{
		{name: "an empty type", types: []string{"image/png", ""}, want: `endpoint files.read content type "" is not a media type`},
		{name: "no subtype", types: []string{"image"}, want: `endpoint files.read content type "image" is not a media type`},
		{name: "a type listed twice", types: []string{"image/png", "IMAGE/PNG"}, want: "endpoint files.read lists content type IMAGE/PNG twice"},
	} {
		t.Run(c.name, func(t *testing.T) {
			requireGenerateError(t, newEndpointRegistry(rawEndpoint(c.types...)), c.want)
		})
	}
}
