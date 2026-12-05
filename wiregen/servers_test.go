package wiregen_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
)

// TestOneRouteModel: routes come from a Table alone. WithServers writes the
// document's root servers (OAS 3.1 "OpenAPI Object" servers) and no
// operation carries its own; a types-only registry writes no client.
func TestOneRouteModel(t *testing.T) {
	t.Run("the Registry holds no route list", func(t *testing.T) {
		if _, ok := reflect.TypeFor[wiregen.Registry]().FieldByName("Endpoints"); ok {
			t.Error("Registry still has an Endpoints field")
		}
	})
	t.Run("WithServers writes the root servers", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t))
		r.opts = append(r.opts, wiregen.WithServers(wiregen.Server{
			URL: "http://127.0.0.1:{port}", Description: "the ops listener",
			Variables: map[string]wiregen.ServerVariable{"port": {Default: "8119"}},
		}))
		doc := decodeDoc(t, mustGen(t, r.openapiFile))
		want := `[{"description":"the ops listener","url":"http://127.0.0.1:{port}","variables":{"port":{"default":"8119"}}}]`
		if got := mustJSON(t, doc["servers"]); got != want {
			t.Errorf("root servers = %s\nwant %s", got, want)
		}
		for path, item := range obj(doc["paths"]) {
			for method, op := range obj(item) {
				if _, ok := obj(op)["servers"]; ok {
					t.Errorf("%s %s carries operation servers", method, path)
				}
			}
		}
	})
	t.Run("no WithServers writes no root servers", func(t *testing.T) {
		doc := decodeDoc(t, mustGen(t, tableRegistry(t, derivedTable(t)).openapiFile))
		if _, ok := doc["servers"]; ok {
			t.Errorf("a run without WithServers writes servers %v", doc["servers"])
		}
	})
	t.Run("a types-only registry writes no client", func(t *testing.T) {
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[client.Item]()}
		r.Events = []wiregen.Event{{Name: "tick", Data: wiregen.TypeRef[client.Tick]()}}
		dir := t.TempDir()
		if err := r.generate(t.Context(), dir); err != nil {
			t.Fatalf("Generate() = %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "client.gen.ts")); !os.IsNotExist(err) {
			t.Errorf("a types-only registry wrote client.gen.ts (stat err %v)", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "events.gen.ts")); err != nil {
			t.Errorf("events.gen.ts not written: %v", err)
		}
	})
}

// TestWithServers holds each server to OAS 3.1's Server Object
// (https://spec.openapis.org/oas/v3.1.0#server-object) and, where 3.1 is
// silent, to OAS 3.2.0's server URL grammar.
func TestWithServers(t *testing.T) {
	withServers := func(t *testing.T, servers ...wiregen.Server) *testRegistry {
		r := tableRegistry(t, derivedTable(t))
		r.opts = append(r.opts, wiregen.WithServers(servers...))
		return r
	}
	t.Run("each server is written in order", func(t *testing.T) {
		r := withServers(t, wiregen.Server{
			URL: "http://127.0.0.1:{port}", Description: "reachable only from loopback inside the container",
			Variables: map[string]wiregen.ServerVariable{"port": {Default: "9847"}},
		}, wiregen.Server{URL: "https://{host}/v1", Variables: map[string]wiregen.ServerVariable{
			"host": {Default: "a.example", Enum: []string{"a.example", "b.example"}, Description: "the region"},
		}}, wiregen.Server{URL: "https://{the region}.example/", Variables: map[string]wiregen.ServerVariable{
			"the region": {Default: "eu"},
		}})
		want := `[{"description":"reachable only from loopback inside the container","url":"http://127.0.0.1:{port}","variables":{"port":{"default":"9847"}}},` +
			`{"url":"https://{host}/v1","variables":{"host":{"default":"a.example","description":"the region","enum":["a.example","b.example"]}}},` +
			`{"url":"https://{the region}.example/","variables":{"the region":{"default":"eu"}}}]`
		if got := mustJSON(t, decodeDoc(t, mustGen(t, r.openapiFile))["servers"]); got != want {
			t.Errorf("servers = %s\nwant %s", got, want)
		}
	})
	t.Run("the last WithServers wins", func(t *testing.T) {
		r := withServers(t, wiregen.Server{URL: "http://a"})
		r.opts = append(r.opts, wiregen.WithServers(wiregen.Server{URL: "http://b"}))
		if got := mustJSON(t, decodeDoc(t, mustGen(t, r.openapiFile))["servers"]); got != `[{"url":"http://b"}]` {
			t.Errorf("servers = %s, want only the last option's", got)
		}
	})
	for _, tc := range []struct {
		name   string
		server wiregen.Server
		want   string
	}{
		{"no URL", wiregen.Server{}, "WithServers has a server with no URL"},
		{"a placeholder with no variable", wiregen.Server{URL: "http://h:{port}"}, `server "http://h:{port}" uses {port}, which Variables does not define`},
		{"a variable the URL does not use", wiregen.Server{URL: "http://h", Variables: map[string]wiregen.ServerVariable{"port": {Default: "1"}}}, `server "http://h" defines variable "port", which its URL does not use`},
		{"an empty default", wiregen.Server{URL: "http://h:{port}", Variables: map[string]wiregen.ServerVariable{"port": {}}}, `server "http://h:{port}" variable "port" has no Default`},
		{"a default outside the enum", wiregen.Server{URL: "http://h:{port}", Variables: map[string]wiregen.ServerVariable{"port": {Default: "1", Enum: []string{"2"}}}}, `server "http://h:{port}" variable "port" has Default "1", which is not in its Enum`},
		{"an unclosed placeholder", wiregen.Server{URL: "http://h:{port"}, `server "http://h:{port" has an unclosed or nested {`},
		{"a nested placeholder", wiregen.Server{URL: "http://h:{{port}}", Variables: map[string]wiregen.ServerVariable{"port": {Default: "1"}}}, `server "http://h:{{port}}" has an unclosed or nested {`},
		{"an unbalanced close", wiregen.Server{URL: "http://h:port}"}, `server "http://h:port}" has an unbalanced }`},
		{"an empty placeholder", wiregen.Server{URL: "http://h:{}", Variables: map[string]wiregen.ServerVariable{"": {Default: "1"}}}, `server "http://h:{}" has an empty placeholder {}`},
		{"a placeholder twice", wiregen.Server{URL: "http://{h}/{h}", Variables: map[string]wiregen.ServerVariable{"h": {Default: "a"}}}, `server "http://{h}/{h}" uses {h} twice`},
		{"a query", wiregen.Server{URL: "http://h/api?x=1"}, `server "http://h/api?x=1" holds '?' outside a placeholder`},
		{"a fragment after a placeholder", wiregen.Server{URL: "http://{h}/#top", Variables: map[string]wiregen.ServerVariable{"h": {Default: "a"}}}, `server "http://{h}/#top" holds '#' outside a placeholder`},
		{"a space", wiregen.Server{URL: "http://h /a"}, `server "http://h /a" holds ' ' outside a placeholder`},
		{"a control character", wiregen.Server{URL: "http://h/\x7f"}, `server "http://h/\x7f" holds '\x7f' outside a placeholder`},
		{"a bare percent", wiregen.Server{URL: "http://h/100%"}, `server "http://h/100%" holds '%' outside a placeholder`},
		{"a percent with one hex digit", wiregen.Server{URL: "http://h/%2"}, `server "http://h/%2" holds '%'`},
		{"a percent with no hex digits", wiregen.Server{URL: "http://h/%zz"}, `server "http://h/%zz" holds '%'`},
		{"invalid UTF-8", wiregen.Server{URL: "http://h/\xff"}, `server "http://h/\xff" is not valid UTF-8`},
		{"a default holding a query", wiregen.Server{URL: "http://{h}/", Variables: map[string]wiregen.ServerVariable{"h": {Default: "a?b"}}}, `server "http://{h}/" variable "h" value "a?b" holds '?'`},
		{"an enum value holding a brace", wiregen.Server{URL: "http://{h}/", Variables: map[string]wiregen.ServerVariable{"h": {Default: "a", Enum: []string{"a", "b}"}}}}, `variable "h" value "b}" holds '}'`},
		{"an unclosed IPv6 literal", wiregen.Server{URL: "http://["}, `server "http://[" is not a URL reference`},
		{"a port that is no number", wiregen.Server{URL: "http://h:{port}/", Variables: map[string]wiregen.ServerVariable{"port": {Default: "web"}}}, `server "http://h:{port}/" is not a URL reference`},
		{"an http URL with no host", wiregen.Server{URL: "http:///api"}, `server "http:///api" names no host`},
		{"an http authority with a port and no host", wiregen.Server{URL: "http://:8119/api"}, `server "http://:8119/api" names no host`},
		{"a network-path reference with no host", wiregen.Server{URL: "//:8119/api"}, `server "//:8119/api" names no host`},
		{"two enums whose empty values together leave no host", wiregen.Server{URL: "https://{a}{b}/", Variables: map[string]wiregen.ServerVariable{
			"a": {Default: "x", Enum: []string{"x", ""}}, "b": {Default: "y", Enum: []string{"y", ""}},
		}}, `server "https://{a}{b}/" names no host (as "https:///")`},
		{"a path-absolute URL whose empty values together open an authority with no host", wiregen.Server{URL: "/{a}{b}/", Variables: map[string]wiregen.ServerVariable{
			"a": {Default: "x", Enum: []string{"x", ""}}, "b": {Default: "y", Enum: []string{"y", ""}},
		}}, `server "/{a}{b}/" names no host (as "//")`},
		{"more authority value combinations than are checked", manyCombinations("http://", "", "/", 11), `server "http://{v0}{v1}{v2}{v3}{v4}{v5}{v6}{v7}{v8}{v9}{v10}/" has 2048 combinations of the values of its variables before the path, more than the 1024 wiregen checks`},
		{"a default that is not UTF-8", wiregen.Server{URL: "http://{h}/", Variables: map[string]wiregen.ServerVariable{"h": {Default: "\xff"}}}, `variable "h" value "\xff" is not valid UTF-8`},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			requireGenerateError(t, withServers(t, tc.server), tc.want)
		})
	}
	for _, c := range "\"<>\\^`|" {
		u := "http://h/a" + string(c) + "b"
		t.Run(fmt.Sprintf("a literal %q is refused", c), func(t *testing.T) {
			requireGenerateError(t, withServers(t, wiregen.Server{URL: u}), fmt.Sprintf("server %q holds %q outside a placeholder", u, c))
		})
	}
	t.Run("independent path choices after a fixed host are accepted", func(t *testing.T) {
		mustGen(t, withServers(t, manyCombinations("https://h/", "/", "", 11)).openapiFile)
	})
	t.Run("each path choice is still checked", func(t *testing.T) {
		sv := manyCombinations("https://h/", "/", "", 11)
		sv.Variables["v10"] = wiregen.ServerVariable{Default: "a", Enum: []string{"a", "%zz"}}
		requireGenerateError(t, withServers(t, sv), `variable "v10" value "%zz" holds '%'`)
	})
	t.Run("percent-encoding, IPv6 literals and a relative URL are accepted", func(t *testing.T) {
		mustGen(t, withServers(t, wiregen.Server{URL: "http://h/a%20b"}, wiregen.Server{URL: "http://[fe80::1%25eth0]/"},
			wiregen.Server{URL: "http://[::1]:8119"}, wiregen.Server{URL: "/api"}).openapiFile)
	})
}

// manyCombinations is a server of prefix, then n placeholders joined by sep,
// then suffix, each variable of two values.
func manyCombinations(prefix, sep, suffix string, n int) wiregen.Server {
	sv := wiregen.Server{Variables: map[string]wiregen.ServerVariable{}}
	names := make([]string, n)
	for i := range n {
		names[i] = fmt.Sprintf("v%d", i)
		sv.Variables[names[i]] = wiregen.ServerVariable{Default: "a", Enum: []string{"a", "b"}}
	}
	sv.URL = prefix + "{" + strings.Join(names, "}"+sep+"{") + "}" + suffix
	return sv
}
