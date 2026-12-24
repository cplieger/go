package health_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cplieger/go/process/health"
)

// starting embeds a Status and overrides Healthy, as an app that keeps its
// service unready until startup ends would.
type starting struct {
	*health.Status
	done bool
}

func (s *starting) Healthy() bool { return s.done && s.Status.Healthy() }

// TestCheckHandlerReadsAnEmbeddingSignalsOwnHealthy pins that CheckHandler
// reads a type that embeds a *Status through that type's own Healthy, not
// the embedded Status's verdict.
func TestCheckHandlerReadsAnEmbeddingSignalsOwnHealthy(t *testing.T) {
	st := health.NewStatus(health.WithLogger(slog.New(slog.DiscardHandler)))
	st.Set(true)
	h := health.CheckHandler(health.Check{Signal: &starting{Status: st}, Reason: "starting"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("code = %d, want 503: the override says the service is still starting", rec.Code)
	}
}
