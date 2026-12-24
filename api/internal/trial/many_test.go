package trial

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/cplieger/go/api"
)

// One entry that is refused does not stop the others, and stands in the
// answer in the words it would have had alone.
func TestMany(t *testing.T) {
	t.Parallel()
	e := start(t)
	tag := func(body string, heads ...string) answer {
		return e.do(t, "POST", "/api/titles/tags", body, append(heads, full)...)
	}
	a := tag(`{"ids":[3,900,3,4,901],"tag":"seen"}`)
	const refused = `{"id":900,"code":"no_such_title","message":"No title has this number."},{"id":901,"code":"no_such_title","message":"No title has this number."}`
	if a.status != 200 || a.body != `{"done":2,"refused":[`+refused+`]}` {
		t.Error(a.status, a.body)
	}
	if a = tag(`{"ids":[3],"tag":"seen"}`); a.body != `{"done":1,"refused":[]}` {
		t.Error("one that is already as asked:", a.body)
	}
	var title Title
	if err := json.Unmarshal([]byte(e.do(t, "GET", "/api/titles/3", "", full).body), &title); err != nil || strings.Join(title.Tags, ",") != "seen" || title.Revision != 2 {
		t.Error("tagged more than once:", title, err)
	}
	want(t, tag(`{"ids":[],"tag":"seen"}`), 400, "invalid_request")
	want(t, tag(`{"ids":[`+strings.Repeat("1,", 500)+`1],"tag":"seen"}`), 400, "invalid_request")

	// What nobody described ends the call, and nothing of it goes out.
	a = tag(`{"ids":[5,667,6],"tag":"seen"}`)
	want(t, a, 500, "internal_error")
	if strings.Contains(a.body, "secret") {
		t.Error(a.body)
	}
	if a = e.do(t, "GET", "/api/titles/6", "", full); strings.Contains(a.body, "seen") {
		t.Error("it went on after an error:", a.body)
	}
}

// The words of a refusal reach the answer only when the call names its code,
// a caller who is gone ends the work, and Each works nowhere else.
func TestEach(t *testing.T) {
	t.Parallel()
	late := api.Code{Name: "too_late", Status: 409, About: "Too late.", Values: map[string]string{"by": "integer"}}
	type input struct {
		Body struct {
			IDs []string `json:"ids" max:"9"`
		}
	}
	ran := 0
	call := one("POST", "/a", api.Do(func(ctx context.Context, in input) (api.Many[string], error) {
		ctx, stop := context.WithCancelCause(ctx)
		defer stop(nil)
		return api.Each(ctx, in.Body.IDs, func(_ context.Context, id string) error {
			ran++
			switch id {
			case "late":
				return &api.Error{Code: late, Message: late.About, Detail: map[string]any{"by": 3}}
			case "strange":
				return api.Refuse(NoTitle, "")
			case "internal":
				return api.Refuse(api.Internal, "")
			case "gone":
				stop(errors.New("the caller left"))
			}
			return nil
		})
	}))
	call.Codes = []api.Code{late}
	e := small(t, nil, call)
	for _, c := range []struct {
		ids, want string
		status    int
		ran       int
	}{
		{`"late","b"`, `{"done":1,"refused":[{"id":"late","code":"too_late","message":"Too late.","detail":{"by":3}}]}`, 200, 2},
		{`"strange","b"`, "internal_error", 500, 1},
		{`"internal","b"`, "internal_error", 500, 1},
		{`"gone","b"`, "internal_error", 500, 1},
	} {
		ran = 0
		if a := e.do(t, "POST", "/a", `{"ids":[`+c.ids+`]}`, key); a.status != c.status || !strings.Contains(a.body, c.want) || ran != c.ran {
			t.Errorf("%s: %d %s, ran %d times", c.ids, a.status, a.body, ran)
		}
	}
	if _, err := api.Each(t.Context(), []int{1}, func(context.Context, int) error { return nil }); err == nil {
		t.Error("Each works outside a call")
	}
}
