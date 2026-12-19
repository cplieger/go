//go:build integration

package wiregen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/wide"
)

// TestUnionSendChecks: a union request body is checked per case before
// send, a member only one case carries and a case's typed payload
// included, so the client compiles under the strict tsconfig and refuses
// what the binder refuses, or, for a payload the binder keeps as bytes,
// what encoding/json refuses decoding it as its case's type.
func TestUnionSendChecks(t *testing.T) {
	d, err := httpwire.Derive(wide.CmdTable(), nil)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	r := tableRegistry(t, d)
	r.Unions = []wiregen.Union{{
		Type: wiregen.TypeRef[wide.Cmd](), Tag: "type", Payload: "payload",
		Cases:        map[string][]string{"send": {"chat_id"}, "post": nil, "ping": nil},
		PayloadTypes: map[string]wiregen.Type{"send": {}, "post": wiregen.TypeRef[wide.Wide64](), "ping": {}},
	}}
	cases := []struct {
		name, body string
		ok         bool
	}{
		{"a case without checked members", `{"type":"ping"}`, true},
		{"a case-only member at int64's top", `{"type":"send","chat_id":"9223372036854775807"}`, true},
		{"a case-only member one past int64", `{"type":"send","chat_id":"9223372036854775808"}`, false},
		{"a payload at uint64's top", `{"type":"post","payload":{"v":"18446744073709551615"}}`, true},
		{"a payload one past uint64", `{"type":"post","payload":{"v":"18446744073709551616"}}`, false},
	}
	doc := mustGen(t, r.openapiFile)
	var payloads []error
	bind := httpwire.Bind("cmds.send", func(_ context.Context, c httpwire.Call[none, none, wide.Cmd, none]) (wide.Counter, error) {
		if c.Body.Type == "post" {
			var p wide.Wide64
			payloads = append(payloads, json.Unmarshal(*c.Body.Payload, &p))
		}
		return wide.Counter{}, nil
	})
	api := startAPI(t, wide.CmdTable(), []httpwire.Binding{bind}, []byte(doc))
	var main strings.Builder
	main.WriteString("import { cmdsSendEndpoint } from \"./client.gen.js\";\n")
	for _, c := range cases {
		main.WriteString("console.log(cmdsSendEndpoint.request({ body: " + c.body + " }) === undefined ? \"refused\" : \"sent\");\n")
	}
	out := runHTTPWireTS(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": main.String()})
	sent := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(sent) != len(cases) {
		t.Fatalf("node printed %d lines, want %d:\n%s", len(sent), len(cases), out)
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			payloads = nil
			w := send(t, api, http.MethodPost, "/api/cmds/send", c.body)
			ok := w.Code == http.StatusOK && (len(payloads) == 0 || payloads[0] == nil)
			if ok != c.ok {
				t.Errorf("the binder answered %d %s, payload decodes %v, want ok %v", w.Code, w.Body, payloads, c.ok)
			}
			if want := map[bool]string{true: "sent", false: "refused"}[c.ok]; sent[i] != want {
				t.Errorf("cmdsSendEndpoint.request = %s, want %s", sent[i], want)
			}
		})
	}
}
