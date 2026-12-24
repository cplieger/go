package probe_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"

	"github.com/cplieger/go/process/health/probe"
)

// ExampleCheck shows the multi-URL probe behind cmd/probe: all URLs
// must answer 2xx within one shared timeout.
func ExampleCheck() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	code := probe.Check(os.Stderr, probe.DefaultTimeout, srv.URL)
	fmt.Println("exit code:", code)
	// Output:
	// exit code: 0
}

// ExampleCheckSetting shows the mode a service's own health subcommand uses:
// it builds the URL from the listen address and reports a failure by the name
// of the setting that address came from, so no part of the value is printed.
func ExampleCheckSetting() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	code := probe.CheckSetting(os.Stdout, probe.DefaultTimeout, "LISTEN_ADDR", srv.Listener.Addr().String(), "/healthz")
	fmt.Println("exit code:", code)
	// Output:
	// unhealthy: LISTEN_ADDR: answered 503 Service Unavailable
	// exit code: 1
}

// A listener on every address is probed on loopback; an address that makes no
// URL gives an error the caller prints beside the name of its own setting.
func ExampleLocalURL() {
	for _, addr := range []string{":8080", "[::1]:8080", "8080"} {
		u, err := probe.LocalURL(addr, "/healthz")
		if err != nil {
			fmt.Println("error:", err)
			continue
		}
		fmt.Println(u)
	}
	// Output:
	// http://127.0.0.1:8080/healthz
	// http://[::1]:8080/healthz
	// error: the listen address is not a host and a port
}
