//go:build integration

package wiregen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// detailMain reads notes.read's answer for each path in ANSWERS through the
// generated client and prints the result's failure, code and detail. The
// arr_failure branch reads detail as table.ArrFailure's type, which tsc
// accepts only when the client narrows it by code.
const detailMain = `import { useFetch } from "./fetch-client.js";
import { ERROR_CODES, notesRead } from "./client.gen.js";
declare const process: { readonly env: Readonly<Record<string, string | undefined>> };
const answers: Record<string, { status: number; headers: Record<string, string>; body: string }> = JSON.parse(process.env.ANSWERS ?? "{}");
useFetch(async (url) => {
  const a = answers[new URL(String(url), "http://fixture.test").pathname]!;
  return new Response(a.body, { status: a.status, headers: a.headers });
});
for (const id of ["right", "wrong", "forged"]) {
  const r = await notesRead({ id });
  if (r.ok) {
    console.log(id, "ok");
  } else if (r.failure === "http" && r.code === "arr_failure") {
    const app: string | undefined = r.detail?.app;
    const transient: boolean | undefined = r.detail?.transient;
    console.log(id, r.failure, r.code, JSON.stringify({ app, status: r.detail?.status, transient }));
  } else {
    console.log(id, r.failure, "code" in r ? r.code : "");
  }
}
console.log("ERROR_CODES detail", typeof ERROR_CODES.arr_failure.detail, "detail" in ERROR_CODES.note_missing);
`

// TestErrorDetailRoundTrip: the binder writes arr_failure's detail from its
// declared type and answers internal_error for a detail of another type;
// the generated client hands back the detail it wrote, typed by code, and
// answers decode for an arr_failure whose detail breaks that type.
func TestErrorDetailRoundTrip(t *testing.T) {
	served := func() *httpwire.Table {
		tbl := servedTable()
		for i := range tbl.Endpoints {
			if tbl.Endpoints[i].Name == "notes.read" {
				tbl.Endpoints[i].Codes = append(tbl.Endpoints[i].Codes, "arr_failure")
			}
		}
		return tbl
	}
	want := table.ArrFailure{App: "sonarr", Status: 503, Transient: true}
	read := httpwire.Bind("notes.read", func(_ context.Context, c httpwire.Call[table.NoteParams, none, none, none]) (table.Note, error) {
		if c.Params.ID == "wrong" {
			return table.Note{}, &httpwire.Error{Code: "arr_failure", Detail: table.Job{ID: "j"}}
		}
		return table.Note{}, &httpwire.Error{Code: "arr_failure", Detail: want}
	})
	bindings := []httpwire.Binding{
		read,
		stub[none, none, table.Registration, httpwire.Status[table.User]]("users.register"),
		httpwire.BindProducer("covers.get", notFound),
		httpwire.BindProducer("auth.sso", notFound),
		httpwire.BindProducer("files.get", notFound),
		httpwire.BindStream("events.stream", http.NotFoundHandler()),
	}
	opts := append(productOptions(t), httpwire.WithSchema(generatedDoc(t, served(), table.GuardCodes)))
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
	for _, id := range []string{"right", "wrong"} {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/notes/"+id, http.NoBody))
		h := map[string]string{}
		for _, k := range []string{"Content-Type", "Wire-Version"} {
			h[k] = rec.Header().Get(k)
		}
		answers["/api/notes/"+id] = answer{Status: rec.Code, Headers: h, Body: rec.Body.String()}
	}
	right := answers["/api/notes/right"]
	var env struct {
		Detail table.ArrFailure `json:"detail"`
		Code   string           `json:"code"`
	}
	if err := json.Unmarshal([]byte(right.Body), &env); err != nil || right.Status != http.StatusBadGateway || env.Code != "arr_failure" || env.Detail != want {
		t.Fatalf("the binder answered %d %s (%v), want 502 arr_failure carrying %+v", right.Status, right.Body, err, want)
	}
	if wrong := answers["/api/notes/wrong"]; wrong.Status != http.StatusInternalServerError || !strings.Contains(wrong.Body, `"internal_error"`) {
		t.Fatalf("a detail of another type answered %d %s, want internal_error", wrong.Status, wrong.Body)
	}
	forged := right
	forged.Body = strings.Replace(right.Body, `"app":"sonarr"`, `"app":5`, 1)
	if forged.Body == right.Body {
		t.Fatalf("the detail %s holds no app member to forge", right.Body)
	}
	answers["/api/notes/forged"] = forged
	b, err := json.Marshal(answers)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANSWERS", string(b))
	r := tableRegistry(t, derive(t, served()))
	out := runHTTPWireTS(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": detailMain})
	wantOut := strings.Join([]string{
		`right http arr_failure {"app":"sonarr","status":503,"transient":true}`,
		"wrong http internal_error",
		"forged decode ",
		"ERROR_CODES detail function false",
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
				ep.Codes = []httpserver.ErrorCode{"job_busy"}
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
