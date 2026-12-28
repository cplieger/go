package wiregen_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// The expected words come from httpwire.ResendOf, which a client's repeat
// follows.

func TestTheDocumentSaysHowAWriteIsSentAgain(t *testing.T) {
	d := derivedTable(t, withRowsNamed("notes.save", "notes.delete", "covers.save", "jobs.import"), func(tb *httpwire.Table) {
		for i := range tb.Endpoints {
			if tb.Endpoints[i].Name == "notes.delete" {
				tb.Endpoints[i].IfMatch, tb.Endpoints[i].Gone = true, "note_missing"
				tb.Endpoints[i].Codes = append(tb.Endpoints[i].Codes, "note_missing")
			}
		}
	})
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		got, has := operationOf(doc, &ep)["x-resend"].(map[string]any)
		switch reads := ep.Method == http.MethodGet || ep.Method == http.MethodHead; {
		case reads && has:
			t.Errorf("%s: a read says x-resend %v", ep.Name, got)
		case !reads && got["by"] != httpwire.ResendOf(&ep).String():
			t.Errorf("%s: x-resend is %v, want by %s", ep.Name, got, httpwire.ResendOf(&ep))
		}
	}
	for name, want := range map[string]string{
		"notes.save":   `{"by":"tag"}`,
		"notes.delete": `{"by":"tag","gone":"note_missing"}`,
		"covers.save":  `{"by":"never"}`,
		"jobs.import":  `{"by":"key"}`,
	} {
		if got := jsonOf(t, operationOf(doc, rowNamed(t, d, name))["x-resend"]); got != want {
			t.Errorf("%s: x-resend is %s, want %s", name, got, want)
		}
	}
	client := mustGen(t, tableRegistry(t, d).clientFile)
	for name, want := range map[string]string{
		"notes.save":   "replay: { tag: true },",
		"notes.delete": `replay: { tag: true, gone: "note_missing" },`,
		"covers.save":  "",
		"jobs.import":  "replay: { windowMs: 86400000 },",
	} {
		_, spec, _ := strings.Cut(client, `operation: "`+name+`"`)
		spec, _, _ = strings.Cut(spec, "\n    };")
		if _, got, _ := strings.Cut(spec, "      replay:"); strings.TrimSpace(strings.TrimPrefix(want, "replay:")) != strings.TrimSpace(got) {
			t.Errorf("%s: the client's spec ends in %q, want %q", name, got, want)
		}
	}
}
