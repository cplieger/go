package httpclient_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
)

// own is an error with words of its own over a cause.
type own struct {
	err  error
	says func() string
}

func (e own) Error() string    { return "own" }
func (e own) Unwrap() error    { return e.err }
func (e own) Describe() string { return e.says() }

func says(s string) func() string { return func() string { return s } }

// endless is a tree without an end.
type endless struct{ n int }

func (e endless) Error() string { return "endless" }
func (e endless) Unwrap() error { return endless{e.n + 1} }

func dial(err error) error {
	return &url.Error{Op: "Get", URL: "https://u:SECRET@nas.home.example/?key=SECRET", Err: &net.OpError{
		Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 9, 8, 7), Port: 443}, Err: err,
	}}
}

func TestDescribe(t *testing.T) {
	t.Parallel()
	dns := func(e net.DNSError) error {
		e.Name, e.Server, e.Err = "nas.home.example", "10.9.8.1:53", "SECRET"
		return dial(&e)
	}
	tunnel := func(op string, err error) error {
		return &net.OpError{Op: op, Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 9, 8, 6), Port: 3128}, Err: err}
	}
	for want, errs := range map[string][]error{
		"The name server did not answer in time.":              {dns(net.DNSError{IsTimeout: true, IsTemporary: true})},
		"The name server could not look up the server's name.": {dns(net.DNSError{IsTemporary: true})},
		"The server's name leads to no address.":               {dns(net.DNSError{IsNotFound: true})},
		"The server's name could not be looked up.":            {dns(net.DNSError{})},
		"Nothing answers at the server's address and port.":    {dial(os.NewSyscallError("connect", syscall.ECONNREFUSED))},
		"The server's machine cannot be reached over the network.": {
			dial(os.NewSyscallError("connect", syscall.EHOSTUNREACH)), dial(os.NewSyscallError("connect", syscall.ENETUNREACH)),
		},
		"The connection ended before the answer was complete.": {
			dial(os.NewSyscallError("read", syscall.ECONNRESET)), io.ErrUnexpectedEOF, dial(net.ErrClosed), io.ErrClosedPipe, dial(io.EOF), errors.New("http2: client connection lost"), &url.Error{Op: "Get", URL: "https://nas", Err: io.EOF},
		},
		"No answer came in time.": {
			dial(os.ErrDeadlineExceeded), context.DeadlineExceeded, httpclient.AttemptTimeout(errors.New("SECRET")),
		},
		"The server's certificate comes from an authority that this app does not trust.": {
			dial(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}),
		},
		"The server's certificate is for another name.":                       {dial(&tls.CertificateVerificationError{Err: x509.HostnameError{Host: "nas", Certificate: &x509.Certificate{DNSNames: []string{"tv"}}}}), dial(x509.HostnameError{Host: "nas"})},
		"The server's certificate has no list of names (SAN), and needs one.": {dial(x509.HostnameError{Host: "nas", Certificate: &x509.Certificate{}})},
		"The answer is empty, or it broke off.":                               {io.EOF},
		"The proxy wants a login, or did not accept the one it got.":          {httpclient.NewStatusError(407, 0)},
		"The server's certificate has expired, or is not valid yet.":          {dial(x509.CertificateInvalidError{Reason: x509.Expired, Detail: "SECRET"})},
		"The server's certificate is not valid.":                              {dial(x509.CertificateInvalidError{Reason: x509.NotAuthorizedToSign})},
		"The server answers in plain HTTP where HTTPS is expected.":           {dial(tls.RecordHeaderError{RecordHeader: [5]byte([]byte("HTTP/"))}), http.ErrSchemeMismatch},
		"The secure connection to the server failed.": {
			dial(tls.RecordHeaderError{}), &tls.CertificateVerificationError{Err: errors.New("SECRET")},
			&net.OpError{Op: "remote error", Err: errors.New("SECRET")},
		},
		"The server ended the secure connection: bad certificate.": {&net.OpError{Op: "remote error", Err: tls.AlertError(42)}},
		"The answer is larger than allowed.":                       {&http.MaxBytesError{Limit: 7}},
		"The call was stopped before it ended.":                    {context.Canceled, dial(context.Canceled), errors.Join(dns(net.DNSError{}), context.Canceled)},
		"The request failed, and the cause is not known.":          {errors.New("SECRET"), endless{}, own{errors.New("SECRET"), func() string { panic("SECRET") }}},

		"The server does not accept the key or the sign-in.":                {httpclient.NewStatusError(401, 0)},
		"The server does not allow this.":                                   {httpclient.NewStatusError(403, 0)},
		"The server does not have what was asked for.":                      {httpclient.NewStatusError(404, 0), httpclient.NewStatusError(410, 0)},
		"The server asks for a pause, because too many requests came.":      {httpclient.NewStatusError(429, 0)},
		"The server refused the request.":                                   {httpclient.NewStatusError(400, 0), httpclient.NewStatusError(499, 0)},
		"The server is not available at the moment.":                        {httpclient.NewStatusError(502, 0), httpclient.NewStatusError(503, 0), httpclient.NewStatusError(504, 0)},
		"The server reported a fault of its own.":                           {httpclient.NewStatusError(500, 0), httpclient.NewStatusError(501, 0)},
		"The server points to another address.":                             {httpclient.NewStatusError(302, 0)},
		"The server gave an answer that was not expected.":                  {httpclient.NewStatusError(0, 0), httpclient.NewStatusError(102, 0), httpclient.NewStatusError(304, 0)},
		"The server points from HTTPS to plain HTTP, which is not allowed.": {&url.Error{Op: "Get", URL: "https://nas", Err: &httpclient.RedirectRefusedError{Origin: "http://nas", Reason: httpclient.RedirectDowngrade}}},

		"The proxy could not be reached.":            {tunnel("proxyconnect", os.NewSyscallError("connect", syscall.ECONNREFUSED))},
		"The proxy did not answer in time.":          {tunnel("proxyconnect", os.ErrDeadlineExceeded)},
		"The proxy closed the connection.":           {tunnel("proxyconnect", io.EOF), tunnel("proxyconnect", os.NewSyscallError("read", syscall.ECONNRESET))},
		"The proxy's name could not be looked up.":   {tunnel("proxyconnect", &net.DNSError{IsNotFound: true, Name: "proxy.home.example"})},
		"The secure connection to the proxy failed.": {tunnel("proxyconnect", &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}})},

		"My own words.": {own{dns(net.DNSError{}), says("My own words.")}, dial(own{context.DeadlineExceeded, says("My own words.")})},
	} {
		for _, err := range errs {
			for how, e := range map[string]error{
				"":           err,
				"wrapped ":   fmt.Errorf("nas.home.example: %w", httpclient.MarkTransient(err)),
				"log-safe ":  httpclient.LogSafeError(err),
				"both ways ": httpclient.LogSafeError(fmt.Errorf("nas: %w", err)),
			} {
				if got := httpclient.Describe(e); got != want {
					t.Errorf("Describe(%s%T: %v) = %q, want %q", how, err, err, got, want)
				}
			}
		}
	}
	if got := httpclient.Describe(nil); got != "" {
		t.Errorf("Describe(nil) = %q, want nothing", got)
	}
}

// Each reason has a sentence of its own, and a number that is no reason has one too.
func TestDescribe_everyReason(t *testing.T) {
	t.Parallel()
	type reason interface{ Describe() string }
	for name, of := range map[string]func(n int) reason{
		"Cause":              func(n int) reason { return httpclient.Cause(n) },
		"RedirectReason":     func(n int) reason { return httpclient.RedirectReason(n + 1) },
		"ProxyConnectReason": func(n int) reason { return httpclient.ProxyConnectReason(n + 1) },
	} {
		seen, n := map[string]bool{}, 0
		for ; !strings.HasPrefix(fmt.Sprint(of(n)), name+"("); n++ {
			s := of(n).Describe()
			if s == "" || seen[s] || !strings.HasSuffix(s, ".") || strings.ToUpper(s[:1]) != s[:1] {
				t.Errorf("%v: %q is taken twice or no sentence", of(n), s)
			}
			seen[s] = true
		}
		if n < 5 {
			t.Errorf("%s: %d reasons looked at, want all", name, n)
		}
		if s := of(n).Describe(); s == "" {
			t.Errorf("%s: no words for a number after the last", name)
		}
	}
	for name, d := range map[string]reason{
		"StatusError": (*httpclient.StatusError)(nil), "RedirectRefusedError": (*httpclient.RedirectRefusedError)(nil), "ProxyConnectError": (*httpclient.ProxyConnectError)(nil),
	} {
		if d.Describe() == "" {
			t.Errorf("a nil *%s has no words", name)
		}
	}
}

// A stream of HTTP/2 that a server ends in the middle of its answer.
func TestDescribe_brokenStream(t *testing.T) {
	t.Parallel()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "half")
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	if got, want := httpclient.Describe(err), httpclient.CauseReset.Describe(); resp.ProtoMajor != 2 || got != want {
		t.Errorf("HTTP/%d: Describe(%v) = %q, want HTTP/2 and %q", resp.ProtoMajor, err, got, want)
	}
}

// What a real server and a real client meet.
func TestDescribe_real(t *testing.T) {
	t.Parallel()
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	secure, plain, gone := httptest.NewTLSServer(ok), httptest.NewServer(ok), httptest.NewServer(ok)
	gone.Close()
	picky := httptest.NewUnstartedServer(ok)
	picky.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	picky.StartTLS()
	for _, s := range []*httptest.Server{secure, plain, picky} {
		s.Config.ErrorLog = nil
		t.Cleanup(s.Close)
	}
	for _, c := range []struct {
		client *http.Client
		url    string
		want   string
	}{
		{&http.Client{}, secure.URL, "The server's certificate comes from an authority that this app does not trust."},
		{&http.Client{}, strings.Replace(plain.URL, "http:", "https:", 1), "The server answers in plain HTTP where HTTPS is expected."},
		{&http.Client{}, gone.URL, "Nothing answers at the server's address and port."},
		{picky.Client(), picky.URL, "The server ended the secure connection: certificate required."},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.url, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		if got := httpclient.Describe(err); got != c.want {
			t.Errorf("Describe(%v) = %q, want %q", err, got, c.want)
		}
	}
}
