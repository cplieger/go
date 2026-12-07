//go:build integration

package wiregen_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// setsAccountMain prints each listed descriptor's setsAccount ("absent" when
// the spec has no such member) and, for every ENDPOINTS row, whether the
// client exports its function, by the camel join of the row's name.
const setsAccountMain = `import * as gen from "./client.gen.js";
import {
  authSsoEndpoint, notesReadEndpoint, sessionCallbackEndpoint, sessionSignInEndpoint, sessionTicketEndpoint, usersRegisterEndpoint,
} from "./client.gen.js";

const flag = (s: { readonly setsAccount?: true } | undefined): unknown => s !== undefined && Object.hasOwn(s, "setsAccount") ? s.setsAccount : "absent";
const camel = (name: string): string => name.split(".").map((p, i) => i === 0 ? p : p[0].toUpperCase() + p.slice(1)).join("");
const exports = gen as unknown as Record<string, unknown>;
console.log(JSON.stringify({
  flags: {
    "session.signIn": flag(sessionSignInEndpoint.request({ body: { name: "n" } })),
    "session.callback": flag(sessionCallbackEndpoint.request()),
    "session.ticket": flag(sessionTicketEndpoint.request()),
    "notes.read": flag(notesReadEndpoint.request({ id: "n1" })),
    "users.register": flag(usersRegisterEndpoint.request({ body: { name: "n" } })),
    "auth.sso": flag(authSsoEndpoint.request()),
  },
  functions: Object.fromEntries(Object.keys(gen.ENDPOINTS).map((n) => [n, typeof exports[camel(n)] === "function"])),
}));
`

// TestSetsAccount: a SetsCredential row's spec carries setsAccount: true and
// no other row's has the member; a SetsCredential GET, reached only by a
// navigation, gets no client function while a SetsCredential write keeps
// its own (client-contract "What wiregen writes" and EndpointSpec).
func TestSetsAccount(t *testing.T) {
	d := derivedTable(t, withRowsNamed("session.signIn", "session.callback", "session.ticket"))
	out := runHTTPWireTS(t, tableRegistry(t, d), map[string]string{"api-client.ts": transportTS(t), "main.ts": setsAccountMain})
	var got struct {
		Flags     map[string]any  `json:"flags"`
		Functions map[string]bool `json:"functions"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("node output %q: %v", out, err)
	}
	t.Run("the flag", func(t *testing.T) {
		want := map[string]any{
			"session.signIn": true, "session.callback": true, "session.ticket": true,
			"notes.read": "absent", "users.register": "absent", "auth.sso": "absent",
		}
		if !maps.Equal(got.Flags, want) {
			t.Errorf("setsAccount by row = %v, want %v", got.Flags, want)
		}
	})
	t.Run("the functions", func(t *testing.T) {
		want := map[string]bool{}
		for _, ep := range tableRows(d) {
			navigated := ep.SetsCredential && ep.Method == http.MethodGet
			want[ep.Name] = (ep.Kind == httpwire.JSON || ep.Kind == httpwire.Raw) && !navigated
		}
		if !want["session.signIn"] || want["session.ticket"] {
			t.Fatalf("the table lost its SetsCredential write or Raw GET: %v", want)
		}
		if !maps.Equal(got.Functions, want) {
			t.Errorf("function by row = %v, want %v", got.Functions, want)
		}
	})
}
