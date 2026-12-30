package webhook

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
)

// The log of an app finds the short word through the error, and nothing it finds there has
// the key that stands in the address.
func TestError_theWordForTheLog(t *testing.T) {
	const key = "sentinel-made-up"
	srv := httptest.NewServer(http.NotFoundHandler())
	x := get(t, "home-assistant")
	v := set(values(x), "address", srv.URL+"/"+key)

	r := sender().Send(t.Context(), x, v, nasty(), named(srv))
	if r.Status != http.StatusNotFound || r.Err == nil || errors.Unwrap(r.Err) != nil || httpclient.CauseWord(r.Err) != "" {
		t.Errorf("an answer of 404 gives %+v with the cause %v", r, errors.Unwrap(r.Err))
	}
	srv.Close()
	r = sender().Send(t.Context(), x, v, nasty(), named(srv))
	if got := httpclient.CauseWord(r.Err); got != "refused" {
		t.Errorf("CauseWord = %q, want refused", got)
	}
	if !errors.Is(r.Err, syscall.ECONNREFUSED) {
		t.Errorf("%v is not ECONNREFUSED", r.Err)
	}
	if why := errors.Unwrap(r.Err); why == nil || strings.Contains(why.Error(), strings.TrimPrefix(srv.URL, "http://")) {
		t.Errorf("the cause is %v, want one without the server's address", why)
	}
	for err := r.Err; err != nil; err = errors.Unwrap(err) {
		if s := fmt.Sprintf("%v %+v %#v", err, err, err); strings.Contains(s, key) {
			t.Errorf("%T shows the key: %s", err, s)
		}
	}
}

// A server that takes the message and closes the connection without an answer.
func TestError_theServerHangsUp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("Hijack: %v", err)
			return
		}
		_ = c.Close()
	}))
	defer srv.Close()
	x := get(t, "home-assistant")
	r := sender().Send(t.Context(), x, set(values(x), "address", srv.URL), nasty(), named(srv))
	if got := httpclient.CauseWord(r.Err); got != "reset" {
		t.Errorf("CauseWord(%v) = %q, want reset", r.Err, got)
	}
	if want := httpclient.CauseReset.Describe(); r.Cause != want || r.Outcome != Again || !r.Unsure {
		t.Errorf("Send = %+v, want %q, to be sent again, and unsure", r, want)
	}
}
