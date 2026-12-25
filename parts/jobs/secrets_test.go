package jobs

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/process/job"
)

// Whoever may see the jobs sees neither what one was started with nor the
// text of its error: both can hold a key.
func TestNothingSecretGoesOut(t *testing.T) {
	quiet := slog.New(slog.DiscardHandler)
	r, calls, err := New(t.Context(), job.Config{Log: quiet, Kinds: []job.Kind{
		{Name: "fetch", Work: func(context.Context, *job.Run) error {
			return errors.New("GET https://site.example?key=hidden: refused")
		}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan struct{})
	go func() { r.Run(ctx); close(over) }()
	defer func() { stop(); <-over }()
	calls = append(calls, Start(r, "fetch", "/api/fetch", api.SignedIn, "Fetches.", func(context.Context, struct{}) (string, any, error) {
		return "site", map[string]string{"key": "hidden"}, nil
	}))
	guard := func(r *http.Request, _ string) (*api.Who, error) {
		return &api.Who{ID: "ann", Name: "ann", Context: r.Context()}, nil
	}
	h, err := api.New(api.Config{Title: "t", Version: "1.0", Log: quiet, Calls: calls, Permissions: []api.Permission{Read, Stop}, Guard: guard})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(method, path string) string {
		w := httptest.NewRecorder()
		h.For(guard).ServeHTTP(w, httptest.NewRequest(method, path, http.NoBody))
		return w.Body.String()
	}
	answers := ask("POST", "/api/fetch")
	id := r.List()[0].ID
	answers += ask("GET", "/api/jobs/"+id+"/wait") + ask("GET", "/api/jobs/"+id) + ask("GET", "/api/jobs")
	if !strings.Contains(answers, `"state":"failed"`) || strings.Contains(answers, "hidden") {
		t.Error(answers)
	}
}
