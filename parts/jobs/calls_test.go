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

	"github.com/cplieger/go/api"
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
	if d := string(h.Describe()); !strings.Contains(d, `"interrupted"`) || !strings.Contains(d, `"jobs"`) {
		t.Error("the description misses the states, or that jobs tell their changes")
	}
	if !heard.Load() {
		t.Error("the app's own Changed was not called")
	}
}
