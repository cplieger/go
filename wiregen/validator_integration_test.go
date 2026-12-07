//go:build integration

package wiregen_test

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// validatorRows is a Public conditional GET beside a session one: only the
// Public row's answer may be stored and revalidated, since httpwire answers
// every authenticated request no-store (client-contract "What wiregen
// writes", owner ruling R5).
func validatorRows(t *testing.T) *testRegistry {
	t.Helper()
	row := func(name, path string, access httpwire.Access) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodGet, Path: path, Kind: httpwire.Raw, ContentTypes: []string{"image/png"},
			Conditional: true, Params: typ[client.ItemParams](), Access: access,
		}
	}
	return newEndpointRegistry(t,
		row("cover.public", "/api/public/{id}", httpwire.Access{Class: httpwire.Public}),
		row("cover.private", "/api/private/{id}", httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}}),
	)
}

// TestPublicOnlyValidator: only a Public conditional GET takes the
// ifNoneMatch argument and has a NotModified arm, with and without a
// validator as its overloads say; an authenticated conditional row's
// function and request() take neither, so opts is its second argument.
// Source: client-contract "What wiregen writes" and "wiregen's suite".
func TestPublicOnlyValidator(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		main := `import type { ConditionalSpec, EndpointSpec } from "./api-client.js";
import { coverPrivate, coverPrivateEndpoint, coverPublic, coverPublicEndpoint } from "./client.gen.js";

type Has304<F extends (...a: never[]) => unknown> = Extract<Awaited<ReturnType<F>>, { notModified: true }> extends never ? false : true;
const etag = "\"v1\"";
const tagged = await coverPublic({ id: "a" }, etag);
export const held: true | undefined = tagged.ok && tagged.status === 304 ? tagged.notModified : undefined;
const untagged = await coverPublic({ id: "a" });
export const fresh: 200 | undefined = untagged.ok ? untagged.status : undefined;
export const publicSpec: ConditionalSpec<200> | undefined = coverPublicEndpoint.request({ id: "a" }, etag);
export const plainSpec: EndpointSpec<200, "GET"> | undefined = coverPublicEndpoint.request({ id: "a" });
export const public304: Has304<typeof coverPublic> = true;
const own = await coverPrivate({ id: "a" }, { timeoutMs: 1000 });
export const ownStatus: 200 | undefined = own.ok ? own.status : undefined;
export const privateSpec: EndpointSpec<200, "GET"> | undefined = coverPrivateEndpoint.request({ id: "a" });
export const private304: Has304<typeof coverPrivate> = false;
`
		dir := httpwireProject(t, validatorRows(t), map[string]string{"api-client.ts": transportTS(t), "main.ts": main})
		if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
			t.Errorf("tsc: %v\n%s", err, out)
		}
	})
	refused := map[string]struct{ main, want string }{
		"no validator on the session row's function": {`import { coverPrivate } from "./client.gen.js";
export const r = coverPrivate({ id: "a" }, "\"v1\"");
`, "TS2559"},
		"no validator on the session row's request": {`import { coverPrivateEndpoint } from "./client.gen.js";
export const s = coverPrivateEndpoint.request({ id: "a" }, "\"v1\"");
`, "TS2554"},
	}
	for name, c := range refused {
		t.Run(name, func(t *testing.T) {
			tscRefuses(t, httpwireProject(t, validatorRows(t), map[string]string{"api-client.ts": transportTS(t), "main.ts": c.main}), c.want)
		})
	}
}
