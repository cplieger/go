package httpclient

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"testing"
	"unsafe"
)

const cleanDefaultEnv = "HTTPCLIENT_TEST_CLEAN_DEFAULT_TRANSPORT"

// baseTransport matches net/http's DefaultTransport in every exported field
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
	base := baseTransport()
	if base.Proxy != nil {
		t.Error("baseTransport has a Proxy, want none")
	}
	dv, bv := reflect.ValueOf(def).Elem(), reflect.ValueOf(base).Elem()
	for i := range dv.NumField() {
		f := dv.Type().Field(i)
		switch {
		case !f.IsExported() || f.Name == "Proxy" || f.Name == "DialContext":
		case f.Type.Kind() == reflect.Func:
			if !dv.Field(i).IsNil() || !bv.Field(i).IsNil() {
				t.Errorf("%s: DefaultTransport's set %v, baseTransport's set %v, want neither", f.Name, !dv.Field(i).IsNil(), !bv.Field(i).IsNil())
			}
		case !reflect.DeepEqual(dv.Field(i).Interface(), bv.Field(i).Interface()):
			t.Errorf("%s = %#v, want DefaultTransport's %#v", f.Name, bv.Field(i).Interface(), dv.Field(i).Interface())
		}
	}
	if got, want := dialerOf(t, base.DialContext), dialerOf(t, def.DialContext); !reflect.DeepEqual(got, want) {
		t.Errorf("baseTransport dialer = %+v, want DefaultTransport's %+v", got, want)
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
