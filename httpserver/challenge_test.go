package httpserver_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/core/textsafe"
	"github.com/cplieger/go/httpserver/v3"
)

func TestSetChallenge(t *testing.T) {
	t.Run("one challenge replaces what was set", func(t *testing.T) {
		h := http.Header{}
		h.Set("WWW-Authenticate", "Stale")
		httpserver.SetChallenge(h, textsafe.Challenge{Scheme: "Bearer"})
		if got := h.Values("WWW-Authenticate"); !slices.Equal(got, []string{"Bearer"}) {
			t.Errorf("WWW-Authenticate = %q, want [Bearer]", got)
		}
	})
	t.Run("several challenges, one line each, in order", func(t *testing.T) {
		h := http.Header{}
		httpserver.SetChallenge(h,
			textsafe.Challenge{Scheme: "Bearer", Params: []textsafe.AuthParam{{Name: "realm", Value: "a"}}},
			textsafe.Challenge{Scheme: "Basic", Params: []textsafe.AuthParam{{Name: "realm", Value: "a"}}},
		)
		want := []string{`Bearer realm="a"`, `Basic realm="a"`}
		if got := h.Values("WWW-Authenticate"); !slices.Equal(got, want) {
			t.Errorf("WWW-Authenticate = %q, want %q", got, want)
		}
	})
}
