//go:build integration

package wiregen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// detailMain reads notes.get's answer for each path in ANSWERS through the
// generated client and prints the result's failure, code and detail. Each
// detailed branch reads detail as its code's type, which tsc accepts only
// when the client types it by code, and the last line names each code's
// detail decoder; users.register, whose codes declare no detail, reads its
// answer once.
const detailMain = `import { useFetch } from "./fetch-client.js";
import { ERROR_CODES, notesGet, usersRegister } from "./client.gen.js";
declare const process: { readonly env: Readonly<Record<string, string | undefined>> };
const answers: Record<string, { status: number; headers: Record<string, string>; body: string }> = JSON.parse(process.env["ANSWERS"] ?? "{}");
useFetch(async (url) => {
  const a = answers[new URL(String(url), "http://fixture.test").pathname]!;
  return new Response(a.body, { status: a.status, headers: a.headers });
});
for (const id of JSON.parse(process.env["IDS"] ?? "[]") as string[]) {
  const r = await notesGet({ id });
  if (r.ok) {
    console.log(id, "ok");
  } else if (r.failure === "http" && (r.code === "arr_failure" || r.code === "arr_timeout")) {
    const app: string | undefined = r.detail?.app;
    const transient: boolean | undefined = r.detail?.transient;
    console.log(id, r.failure, r.code, JSON.stringify({ app, status: r.detail?.status, transient }));
  } else if (r.failure === "http" && r.code === "job_lost") {
    const job: string | undefined = r.detail?.id;
    console.log(id, r.failure, r.code, JSON.stringify({ id: job }));
  } else {
    console.log(id, r.failure, "code" in r ? r.code : "");
  }
}
const u = await usersRegister({ body: { name: "a" } });
console.log("register", u.ok ? "ok" : u.failure, "code" in u ? u.code : "");
console.log("ERROR_CODES detail", ERROR_CODES.arr_failure.detail.name, ERROR_CODES.arr_timeout.detail.name, ERROR_CODES.job_lost.detail.name, "detail" in ERROR_CODES.arr_down);
`

// TestErrorDetailRoundTrip: the binder writes each detailed code's detail
// and answers internal_error for one of another type; the client hands it
// back typed by code, nothing for a bare or plain code, decode for a detail
// that breaks its code's type or holds an unsafe integer, and refused for a
// code the row does not answer. One on a plain code, on any row, leaves the
// refusal as it is, since a later version may give the code one. A detail
// whose text rounds to a safe integer reaches the decoder already rounded.
func TestErrorDetailRoundTrip(t *testing.T) {
	served := func() *httpwire.Table {
		tbl := table.Table()
		detailCodes(t, tbl, "notes.get")
		return tbl
	}
	failure := table.ArrFailure{App: "sonarr", Status: 503, Transient: true}
	timeout := table.ArrFailure{App: "radarr"}
	lost := table.Job{ID: "j"}
	raised := map[string]*httpwire.Error{
		"failure": {Code: "arr_failure", Detail: failure},
		"timeout": {Code: "arr_timeout", Detail: timeout},
		"lost":    {Code: "job_lost", Detail: lost},
		"bare":    {Code: "arr_failure"},
		"plain":   {Code: "arr_down"},
		"wrong":   {Code: "arr_failure", Detail: lost},
	}
	read := httpwire.Bind("notes.get", func(_ context.Context, c httpwire.Call[table.NoteParams, none, none, none]) (table.Note, error) {
		return table.Note{}, raised[string(c.Params.ID)]
	})
	p := newProduct()
	bindings := []httpwire.Binding{
		read,
		p.startJob(),
		stub[none, none, table.Registration, httpwire.Status[table.User]]("users.register"),
		httpwire.BindProducer("covers.get", notFound[table.NoteParams]),
		httpwire.BindProducer("auth.sso", notFound[none]),
		httpwire.BindProducer("files.get", notFound[table.FileParams]),
		httpwire.BindStream("events.stream", http.NotFoundHandler()),
	}
	opts := append(p.options(t), httpwire.WithSchema(generatedDoc(t, served(), table.GuardCodes)))
	api, err := httpwire.New(served(), bindings, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	type answer struct {
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
		Status  int               `json:"status"`
	}
	answers := map[string]answer{}
	for id := range raised {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/notes/"+id, http.NoBody))
		h := map[string]string{}
		for _, k := range []string{"Content-Type", "Wire-Version"} {
			h[k] = rec.Header().Get(k)
		}
		answers[id] = answer{Status: rec.Code, Headers: h, Body: rec.Body.String()}
	}
	for _, id := range []string{"failure", "timeout", "lost"} {
		var env struct {
			Detail json.RawMessage `json:"detail"`
			Code   string          `json:"code"`
		}
		want, err := json.Marshal(raised[id].Detail)
		if err != nil {
			t.Fatal(err)
		}
		a := answers[id]
		if err := json.Unmarshal([]byte(a.Body), &env); err != nil || a.Status != http.StatusBadGateway || env.Code != string(raised[id].Code) || string(env.Detail) != string(want) {
			t.Fatalf("the binder answered %s with %d %s (%v), want 502 %s carrying %s", id, a.Status, a.Body, err, raised[id].Code, want)
		}
	}
	if wrong := answers["wrong"]; wrong.Status != http.StatusInternalServerError || !strings.Contains(wrong.Body, `"internal_error"`) {
		t.Fatalf("a detail of another type answered %d %s, want internal_error", wrong.Status, wrong.Body)
	}
	// forge answers id with from's answer, old replaced by to: an answer the
	// binder refuses to write.
	forge := func(id, from, old, to string) {
		a := answers[from]
		if !strings.Contains(a.Body, old) {
			t.Fatalf("%s's answer %s holds no %s to forge", from, a.Body, old)
		}
		a.Body = strings.Replace(a.Body, old, to, 1)
		answers[id] = a
	}
	forge("forged", "failure", `"app":"sonarr"`, `"app":5`)
	forge("failure-as-lost", "failure", `"code":"arr_failure"`, `"code":"job_lost"`)
	forge("lost-as-timeout", "lost", `"code":"job_lost"`, `"code":"arr_timeout"`)
	forge("unknown", "plain", `"code":"arr_down"`, `"code":"arr_unheard"`)
	forge("plain-detail", "plain", `"code":"arr_down"`, `"code":"arr_down","detail":{"app":"sonarr"}`)
	forge("unsafe", "failure", `"status":503`, `"status":9007199254740993`)
	forge("unsafe-fraction", "failure", `"status":503`, `"status":503.00000000000001`)
	forge("register", "wrong", `"code":"internal_error"`, `"code":"internal_error","detail":{"app":"sonarr"}`)
	ids := []string{"failure", "timeout", "lost", "bare", "plain", "wrong", "forged", "failure-as-lost", "lost-as-timeout", "unknown", "plain-detail", "unsafe", "unsafe-fraction"}
	byPath := map[string]answer{"/api/users/register": answers["register"]}
	for _, id := range ids {
		byPath["/api/notes/"+id] = answers[id]
	}
	b, err := json.Marshal(byPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANSWERS", string(b))
	b, err = json.Marshal(ids)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("IDS", string(b))
	d := derive(t, served())
	decoder := func(code errcode.Code) string {
		typ, ok := d.Catalog.Detail(code)
		if !ok {
			t.Fatalf("the catalog declares no detail for %s", code)
		}
		return "decode" + typ.Name()
	}
	out := runHTTPWireTS(t, tableRegistry(t, d), map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": detailMain})
	wantOut := strings.Join([]string{
		`failure http arr_failure {"app":"sonarr","status":503,"transient":true}`,
		`timeout http arr_timeout {"app":"radarr","transient":false}`,
		`lost http job_lost {"id":"j"}`,
		"bare http arr_failure {}",
		"plain http arr_down",
		"wrong http internal_error",
		"forged decode ",
		"failure-as-lost decode ",
		"lost-as-timeout decode ",
		"unknown refused arr_unheard",
		"plain-detail http arr_down",
		"unsafe decode ",
		"unsafe-fraction decode ",
		"register http internal_error",
		"ERROR_CODES detail " + decoder("arr_failure") + " " + decoder("arr_timeout") + " " + decoder("job_lost") + " false",
	}, "\n") + "\n"
	if out != wantOut {
		t.Errorf("node output:\n%s\nwant:\n%s", out, wantOut)
	}
}

// TestDetailOnlyOffFunctions: a table whose only detailed code sits on a
// Redirect and a Stream row, which get no client function, compiles under
// the strict tsconfig, noUnusedLocals included, and still exports the
// detail's type for a descriptor's reader.
func TestDetailOnlyOffFunctions(t *testing.T) {
	d := derivedTable(t, func(tbl *httpwire.Table) {
		for i := range tbl.Endpoints {
			ep := &tbl.Endpoints[i]
			switch ep.Name {
			case "jobs.start":
				ep.Codes = []errcode.Code{"job_running"}
			case "auth.sso", "events.stream":
				ep.Codes = append(ep.Codes, "arr_failure")
			}
		}
	})
	main := `import type { ErrorDetails } from "./client.gen.js";
const app: ErrorDetails["arr_failure"]["app"] = "sonarr";
console.log(app);
`
	if out := runHTTPWireTS(t, tableRegistry(t, d), map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": main}); out != "sonarr\n" {
		t.Errorf("node output %q, want sonarr", out)
	}
}
