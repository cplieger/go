package httpwire_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// TestABodiless202 pins RFC 9110 section 15.3.3 on a JSON row: a 202 with
// no Response starts work and answers before it ends, with no body and no
// Content-Type, beside the 204; every other status still needs a body.
func TestABodiless202(t *testing.T) {
	bodiless := func(e *httpwire.Endpoint) {
		e.Keyed, e.Window = false, 0
		e.Response, e.Status = nil, http.StatusAccepted
	}
	for name, tc := range map[string]struct {
		edit    func(*httpwire.Endpoint)
		bind    httpwire.Binding
		refused string // a fragment of Derive's refusal; "" is accepted
	}{
		"a primary 202 with no Response": {
			edit: bodiless,
			bind: httpwire.Bind("jobs.launch", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (httpwire.None, error) {
				return httpwire.None{}, nil
			}),
		},
		"an extra 202 with none beside a body": {
			edit: func(e *httpwire.Endpoint) {
				e.Keyed, e.Window = false, 0
				e.Status, e.Successes = http.StatusCreated, []httpwire.Success{{Status: http.StatusAccepted}}
			},
			bind: httpwire.Bind("jobs.launch", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (httpwire.Status[job], error) {
				return httpwire.Status[job]{Code: http.StatusAccepted}, nil
			}),
		},
		"a 202 with no Response on a Raw row": {
			edit: func(e *httpwire.Endpoint) {
				e.Keyed, e.Window = false, 0
				e.Kind, e.Response, e.ContentTypes = httpwire.Raw, nil, []string{"text/csv"}
				e.Successes = []httpwire.Success{{Status: http.StatusAccepted}}
			},
			refused: "extra success 202",
		},
		"a 201 with no Response": {
			edit:    func(e *httpwire.Endpoint) { bodiless(e); e.Status = http.StatusCreated },
			refused: "status 201",
		},
		"a 200 with no Response beside a bodiless 202": {
			edit: func(e *httpwire.Endpoint) {
				bodiless(e)
				e.Successes = []httpwire.Success{{Status: http.StatusOK}}
			},
			refused: "extra success 200",
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			ep := row(c.tb, "jobs.start")
			ep.Name, ep.Path = "jobs.launch", "/jobs/launch"
			tc.edit(ep)
			_, err := httpwire.Derive(described(c.tb), guardCodes)
			if tc.refused != "" {
				if err == nil || !strings.Contains(err.Error(), `row "jobs.launch": `+tc.refused) {
					t.Fatalf("Derive = %v, want a refusal holding %q", err, tc.refused)
				}
				return
			}
			if err != nil {
				t.Fatalf("Derive = %v, want nil", err)
			}
			c.binds["jobs.start"] = tc.bind
			rec := answer(c.mustBuild(t), request(http.MethodPost, "/api/jobs/launch", `{"kind":"x"}`, "Wire-Version", httpwire.WireVersion(apiDoc(t))))
			if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
				t.Errorf("answer %d %q, want 202 with no body", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); ct != "" {
				t.Errorf("Content-Type = %q, want none", ct)
			}
		})
	}
}
