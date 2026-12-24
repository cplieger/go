package jobs

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/process/command"
	"github.com/cplieger/go/process/job"
)

// The whole way: two people start the same work, one leaves, one may not
// cancel, one may, and every refusal has its code.
func TestCalls(t *testing.T) {
	hold := func(ctx context.Context, w *job.Run) error { <-ctx.Done(); return ctx.Err() }
	quiet := slog.New(slog.DiscardHandler)
	changes := api.NewChanges("1.0")
	var heard atomic.Bool
	r, calls, err := New(t.Context(), job.Config{Log: quiet, Waiting: 1, Changed: func(string, string) { heard.Store(true) }, Kinds: []job.Kind{
		{Name: "scan", Work: hold, Lane: func(string) string { return "all" }},
		{Name: "first", Work: func(context.Context, *job.Run) error { return nil }},
	}}, changes)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan struct{})
	go func() { r.Run(ctx); close(over) }()
	defer func() { stop(); <-over }()
	// Until Run has begun every job waits.
	first, _, err := r.Start(t.Context(), "first", "", "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Wait(t.Context(), first.ID); err != nil {
		t.Fatal(err)
	}

	type scan struct {
		Body struct {
			Title int `json:"title"`
		}
	}
	calls = append(calls, Start(r, "scan", "/api/scan", "scan.start", "Scans one title.", func(_ context.Context, in scan) (string, any, error) {
		return "title:" + strings.Repeat("i", in.Body.Title), in.Body.Title, nil
	}))
	guard := func(r *http.Request, need string) (*api.Who, error) {
		name := r.Header.Get("Authorization")
		if need == Stop.Name && name != "admin" {
			return nil, api.Refuse(api.PermissionNeeded, "no")
		}
		return &api.Who{ID: name, Name: name, Context: r.Context()}, nil
	}
	h, err := api.New(api.Config{
		Title: "t", Version: "1.0", Log: quiet, Calls: calls, Changes: changes,
		Permissions: []api.Permission{Read, Stop, {Name: "scan.start", About: "Scan."}},
		Guard:       guard,
	})
	if err != nil {
		t.Fatal(err)
	}
	send := func(who, method, path, body string, status int, want string) (id string) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", who)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.For(guard).ServeHTTP(w, req)
		got, _ := io.ReadAll(w.Body)
		if w.Code != status || !strings.Contains(string(got), want) {
			t.Fatalf("%s %s %s = %d %s; want %d with %s", who, method, path, w.Code, got, status, want)
		}
		var b StartedJob
		_ = json.Unmarshal(got, &b)
		return b.Job.ID
	}
	id := send("ann", "POST", "/api/scan", `{"title": 1}`, 202, `"how":"started"`)
	if again := send("bob", "POST", "/api/scan", `{"title": 1}`, 202, `"how":"joined"`); again != id {
		t.Errorf("bob joined %s, want %s", again, id)
	}
	waits := send("ann", "POST", "/api/scan", `{"title": 2}`, 202, `"how":"waits"`)
	send("ann", "POST", "/api/scan", `{"title": 3}`, 429, `too_many_jobs`)
	send("ann", "GET", "/api/jobs", "", 200, `"schedule":[]`)
	send("eve", "POST", "/api/jobs/"+id+"/leave", "", 409, `not_your_job`)
	send("ann", "POST", "/api/jobs/"+id+"/leave", "", 200, `"by":["bob"]`)
	send("bob", "POST", "/api/jobs/"+id+"/cancel", "", 403, `permission_needed`)
	send("admin", "POST", "/api/jobs/"+waits+"/cancel", "", 200, `"state":"cancelled"`)
	send("admin", "POST", "/api/jobs/"+waits+"/cancel", "", 409, `job_ended`)
	send("admin", "GET", "/api/jobs/none", "", 404, `no_such_job`)
	send("bob", "GET", "/api/jobs/"+id, "", 200, `"state":"running"`)
	send("bob", "GET", "/api/jobs/none/wait", "", 404, `no_such_job`)
	if d := string(h.Describe()); !strings.Contains(d, `"interrupted"`) || !strings.Contains(d, `"jobs"`) {
		t.Error("the description misses the states, or that jobs tell their changes")
	}
	if !heard.Load() {
		t.Error("the app's own Changed was not called")
	}
}

// The command "run" stays until the job has ended, however often it must ask,
// and its exit code is how that went.
func TestRunCommand(t *testing.T) {
	hold = 20 * time.Millisecond
	defer func() { hold = 50 * time.Second }()
	quiet := slog.New(slog.DiscardHandler)
	r, calls, err := New(t.Context(), job.Config{Log: quiet, Kinds: []job.Kind{{Name: "scan", Work: func(ctx context.Context, w *job.Run) error {
		time.Sleep(100 * time.Millisecond)
		switch w.Job().Target {
		case "good":
			return nil
		case "part":
			return job.Miss("one_away", nil)
		}
		return job.Fail("all_away", nil)
	}}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	type scan struct {
		Body struct {
			What string `json:"what"`
		}
	}
	calls = append(calls, Start(r, "scan", "/api/scan", "scan.start", "Scans.", func(_ context.Context, in scan) (string, any, error) { return in.Body.What, nil, nil }))
	h, err := api.New(api.Config{
		Title: "t", Version: "1.0", Log: quiet, Calls: calls, Permissions: []api.Permission{Read, Stop, {Name: "scan.start", About: "Scan."}},
		Guard: func(r *http.Request, _ string) (*api.Who, error) {
			return &api.Who{ID: "server", Context: r.Context()}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan struct{})
	go func() { r.Run(ctx); close(over) }()
	defer func() { stop(); <-over }()
	for what, want := range map[string]struct {
		code      int
		out, errs string
	}{
		"good": {command.Done, `"state":"done"`, ""},
		"part": {command.Done, `"code":"one_away"`, ""},
		"bad":  {command.Refused, `"state":"failed"`, "failed all_away"},
	} {
		var out, errs strings.Builder
		code := command.Run(t.Context(), command.Env{
			Out: &out, Err: &errs, Describe: h.Describe(),
			Open: func(context.Context) (http.Handler, func() error, error) {
				return h.Bare(), func() error { return nil }, nil
			},
		}, []string{"run", "scan.start", `{"what": "` + what + `"}`})
		if code != want.code || !strings.Contains(out.String(), want.out) || strings.Count(out.String(), "\n") != 1 || !strings.Contains(errs.String(), want.errs) {
			t.Errorf("run %s = %d, %q, %q; want %d, one line with %s, and %q", what, code, out.String(), errs.String(), want.code, want.out, want.errs)
		}
	}
}
