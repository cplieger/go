package httpclient

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"testing"
	"time"
	"unsafe"
)

const cleanDefaultEnv = "HTTPCLIENT_TEST_CLEAN_DEFAULT_TRANSPORT"

// Transport matches net/http's DefaultTransport in every exported field
// but Proxy, its dialer included, so a Go release that changes a default
// fails here and is taken on purpose. The comparison runs in a child process:
// a Clone of the global or a first request through it fills its
// TLSClientConfig, TLSNextProto and HTTP2, so any earlier test in the same
// process would leave the global no longer net/http's default.
func TestBaseTransport_matches_net_http_DefaultTransport(t *testing.T) {
	if os.Getenv(cleanDefaultEnv) == "" {
		t.Parallel()
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), cleanDefaultEnv+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the run in a clean process failed: %v\n%s", err, out)
		}
		return
	}
	def, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatalf("http.DefaultTransport is %T, want *http.Transport", http.DefaultTransport)
	}
	base := Transport()
	if base.Proxy != nil {
		t.Error("Transport has a Proxy, want none")
	}
	dv, bv := reflect.ValueOf(def).Elem(), reflect.ValueOf(base).Elem()
	for i := range dv.NumField() {
		f := dv.Type().Field(i)
		switch {
		case !f.IsExported() || f.Name == "Proxy" || f.Name == "DialContext":
		case f.Type.Kind() == reflect.Func:
			if !dv.Field(i).IsNil() || !bv.Field(i).IsNil() {
				t.Errorf("%s: DefaultTransport's set %v, Transport's set %v, want neither", f.Name, !dv.Field(i).IsNil(), !bv.Field(i).IsNil())
			}
		case !reflect.DeepEqual(dv.Field(i).Interface(), bv.Field(i).Interface()):
			t.Errorf("%s = %#v, want DefaultTransport's %#v", f.Name, bv.Field(i).Interface(), dv.Field(i).Interface())
		}
	}
	if got, want := dialerOf(t, base.DialContext), dialerOf(t, def.DialContext); !reflect.DeepEqual(got, want) {
		t.Errorf("Transport dialer = %+v, want DefaultTransport's %+v", got, want)
	}
}

// dialerOf returns the net.Dialer whose DialContext method value f is.
// net/http keeps its dialer only inside that method value, a closure whose
// word after the code pointer is the receiver (Go's funcval layout); the
// code-pointer check confirms f is such a closure before it is read.
func dialerOf(t *testing.T, f func(context.Context, string, string) (net.Conn, error)) net.Dialer {
	t.Helper()
	if f == nil || reflect.ValueOf(f).Pointer() != reflect.ValueOf((&net.Dialer{}).DialContext).Pointer() {
		t.Fatal("DialContext is not a *net.Dialer's DialContext method value")
	}
	closure := *(**struct {
		fn uintptr
		d  *net.Dialer
	})(unsafe.Pointer(&f))
	return *closure.d
}

// A server that says nothing is given up early; one that has begun may take its time.
func TestHeaderTimeoutLeavesALongAnswerAlone(t *testing.T) {
	const wait = 200 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			w.WriteHeader(http.StatusOK)
			_ = http.NewResponseController(w).Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(3 * wait):
			_, _ = w.Write([]byte("all of it"))
		}
	}))
	defer srv.Close()
	client := New(time.Minute, WithHeaderTimeout(wait))
	if resp, err := client.Get(srv.URL + "/dead"); CauseOf(err) != CauseTimeout {
		if err == nil {
			resp.Body.Close()
		}
		t.Errorf("a dead server: %v, want a timeout", err)
	}
	resp, err := client.Get(srv.URL + "/slow")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err != nil || string(body) != "all of it" {
		t.Errorf("a long answer: %q, %v", body, err)
	}
}
