package httpclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"errors"
	"fmt"
	"go/scanner"
	"go/token"
	"io"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// operand is the caller-supplied or peer-supplied text each boundary below
// puts in an error, and that no record may render.
const operand = "privateMarker-9f2c"

// reduceGet runs one GET through client and returns the reduced error its
// caller would log.
func reduceGet(t *testing.T, client *http.Client, target string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	if err != nil {
		return LogSafeError(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("GET %s succeeded, want the boundary's failure", target)
	}
	return LogSafeError(err)
}

// A proxy that refuses CONNECT answers with its reason phrase, which net/http
// returns as plain text (transport.go, Transport.dialConn), so the reduction
// renders the opaque class and the phrase reaches no record.
func TestLogSafeError_proxy_refusing_connect(t *testing.T) {
	t.Parallel()
	ln := refusingProxy(t)
	proxyURL := &url.URL{Scheme: "http", Host: ln.Addr().String()}
	client := &http.Client{Transport: &http.Transport{
		Proxy: func(*http.Request) (*url.URL, error) { return proxyURL, nil },
	}}
	got := reduceGet(t, client, "https://target.example/x")
	if got.Error() != classTransport {
		t.Errorf("LogSafeError(proxy refusal) = %q, want the opaque class %q", got, classTransport)
	}
	if strings.Contains(got.Error(), operand) {
		t.Errorf("LogSafeError(proxy refusal) = %q, renders the proxy's reason phrase", got)
	}
}

// refusingProxy answers every CONNECT with a 403 whose reason phrase carries
// the operand.
func refusingProxy(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() error = %v", err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			func() {
				defer conn.Close()
				buf := make([]byte, 1024)
				_, _ = conn.Read(buf)
				_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden by "+operand+"\r\n\r\n")
			}()
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	return ln
}

// A certificate whose URI SAN does not parse makes crypto/tls quote the whole
// malformed URI (crypto/tls handshake_client.go, verifyServerCertificate; the
// quote is crypto/x509 parser.go's), so the reduction renders the opaque class.
func TestLogSafeError_certificate_with_a_malformed_uri_san(t *testing.T) {
	t.Parallel()
	addr := badSANServer(t)
	client := &http.Client{Transport: &http.Transport{
		// The certificate never parses, so verification is not what this
		// boundary tests.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12},
	}}
	got := reduceGet(t, client, "https://"+addr+"/x")
	if got.Error() != classTransport {
		t.Errorf("LogSafeError(bad SAN) = %q, want %q", got, classTransport)
	}
	if strings.Contains(got.Error(), operand) {
		t.Errorf("LogSafeError(bad SAN) = %q, renders the certificate's malformed URI", got)
	}
}

// badSANServer serves TLS with a certificate carrying one unparseable URI SAN
// holding the operand, and returns its address.
func badSANServer(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}
	// A space in the scheme makes url.Parse refuse the whole URI, which the
	// x509 parser quotes back (parser.go, parseSANExtension).
	san, err := asn1.Marshal([]asn1.RawValue{{Class: asn1.ClassContextSpecific, Tag: 6, Bytes: []byte("ht tp://" + operand)}})
	if err != nil {
		t.Fatalf("asn1.Marshal(SAN) error = %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "httpclient-bad-san"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtraExtensions: []pkix.Extension{{
			Id:    asn1.ObjectIdentifier{2, 5, 29, 17},
			Value: san,
		}},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate() error = %v", err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("tls.Listen() error = %v", err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	return ln.Addr().String()
}

// An HTTP/2 peer sending a malformed header field name puts that name in a
// StreamError's Cause, which StreamError renders and Unwrap does not expose
// (net/http/internal/http2 errors.go), so the type itself carries the class.
func TestLogSafeError_http2_malformed_header_name(t *testing.T) {
	t.Parallel()
	certs, pool := h2Material(t)
	addr := malformedHeaderServer(t, certs)
	tr := &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: true,
	}
	t.Cleanup(tr.CloseIdleConnections)
	got := reduceGet(t, &http.Client{Transport: tr}, "https://"+addr+"/x")
	if got.Error() != "http2: stream error" {
		t.Errorf("LogSafeError(malformed h2 header) = %q, want %q", got, "http2: stream error")
	}
	if strings.Contains(got.Error(), operand) {
		t.Errorf("LogSafeError(malformed h2 header) = %q, renders the peer's header name", got)
	}
}

// h2Material returns a certificate chain an h2 listener can serve and the
// pool that trusts it, borrowed from an httptest server rather than minted
// here.
func h2Material(t *testing.T) ([]tls.Certificate, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv.TLS.Certificates, pool
}

// malformedHeaderServer speaks just enough HTTP/2 (RFC 9113) to answer one
// request with a HEADERS frame whose first field name is upper-case, which
// RFC 9113 section 8.2.1 forbids, and whose value is the operand. net/http's
// own server cannot send that frame.
func malformedHeaderServer(t *testing.T, certs []tls.Certificate) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() error = %v", err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { serveMalformedHeader(raw, certs) })
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	return ln.Addr().String()
}

const (
	h2FrameSettings = 0x4
	h2FrameHeaders  = 0x1
	h2FlagAck       = 0x1
	h2FlagEndStream = 0x1
	h2FlagEndHdrs   = 0x4
)

func serveMalformedHeader(raw net.Conn, certs []tls.Certificate) {
	conn := tls.Server(raw, &tls.Config{Certificates: certs, NextProtos: []string{"h2"}, MinVersion: tls.VersionTLS12})
	defer conn.Close()
	preface := make([]byte, len("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"))
	if _, err := io.ReadFull(conn, preface); err != nil {
		return
	}
	if err := writeH2Frame(conn, h2FrameSettings, 0, 0, nil); err != nil {
		return
	}
	for {
		typ, flags, stream, err := readH2Frame(conn)
		if err != nil {
			return
		}
		switch {
		case typ == h2FrameSettings && flags&h2FlagAck == 0:
			err = writeH2Frame(conn, h2FrameSettings, h2FlagAck, 0, nil)
		case typ == h2FrameHeaders:
			err = writeH2Frame(conn, h2FrameHeaders, h2FlagEndHdrs|h2FlagEndStream, stream, malformedHeaderBlock())
		}
		if err != nil {
			return
		}
	}
}

// malformedHeaderBlock is ":status: 200" from the HPACK static table (RFC 7541
// appendix A, index 8) followed by a literal field without indexing (RFC 7541
// section 6.2.2) whose name is upper-case and whose value is the operand.
func malformedHeaderBlock() []byte {
	const name = "Bad-Name"
	block := []byte{0x88, 0x00, byte(len(name))}
	block = append(block, name...)
	block = append(block, byte(len(operand)))
	return append(block, operand...)
}

func writeH2Frame(w io.Writer, typ, flags byte, stream uint32, payload []byte) error {
	n := len(payload)
	frame := []byte{byte(n >> 16), byte(n >> 8), byte(n), typ, flags}
	frame = binary.BigEndian.AppendUint32(frame, stream)
	_, err := w.Write(append(frame, payload...))
	return err
}

func readH2Frame(r io.Reader) (typ, flags byte, stream uint32, err error) {
	var hdr [9]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return 0, 0, 0, err
	}
	n := int(hdr[0])<<16 | int(hdr[1])<<8 | int(hdr[2])
	if _, err = io.CopyN(io.Discard, r, int64(n)); err != nil {
		return 0, 0, 0, err
	}
	return hdr[3], hdr[4], binary.BigEndian.Uint32(hdr[5:]) &^ (1 << 31), nil
}

// Each remaining boundary renders its own fixed reason, and none of them
// renders the operand the caller or the peer put in the error.
func TestLogSafeError_boundary_reasons(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want string
		call func(t *testing.T) error
	}{
		{
			// A redirect refusal a caller writes is text this package did
			// not write, whatever it copied out of the request.
			"a CheckRedirect refusal carrying the request path", classTransport,
			func(t *testing.T) error {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/" {
						http.Redirect(w, r, "/"+operand, http.StatusFound)
						return
					}
					w.WriteHeader(http.StatusOK)
				}))
				t.Cleanup(srv.Close)
				client := &http.Client{CheckRedirect: func(req *http.Request, _ []*http.Request) error {
					return fmt.Errorf("refusing a hop to %s", req.URL.Path)
				}}
				return reduceGet(t, client, srv.URL)
			},
		},
		{
			// net/url quotes the escape it refused (net/url url.go,
			// EscapeError).
			"an invalid percent escape in the request URL", "bad request url",
			func(t *testing.T) error {
				return reduceGet(t, http.DefaultClient, "https://host.example/"+operand+"/%zz")
			},
		},
		{
			// net/http quotes the field name it refused (net/http
			// transport.go, validateHeaders).
			"an invalid outgoing header name", classTransport,
			func(t *testing.T) error {
				srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
				t.Cleanup(srv.Close)
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
				if err != nil {
					t.Fatalf("NewRequestWithContext() error = %v", err)
				}
				req.Header[operand+" bad"] = []string{"1"}
				resp, err := http.DefaultClient.Do(req)
				if err == nil {
					resp.Body.Close()
					t.Fatal("the request with an invalid header name succeeded")
				}
				return LogSafeError(err)
			},
		},
		{
			// A reader reports the path it was reading (io/fs, PathError).
			"a body reader reporting its path", "file operation failed",
			func(t *testing.T) error {
				client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{},
						Body:       pathErrorBody{},
					}, nil
				})}
				// The cut is worth another attempt, so what a caller gets and logs is
				// the exhaustion around the reduced cause.
				_, err := GetBytes(t.Context(), client, "https://host.example/x", WithMaxAttempts(1))
				if err == nil || !strings.HasSuffix(err.Error(), ": file operation failed") || strings.Contains(fmt.Sprintf("%v|%+v|%#v", err, err, err), operand) {
					t.Errorf("GetBytes error = %#v, want the exhaustion over the fixed reason, without the path", err)
				}
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("GetBytes error = %v, does not keep its cause", err)
				}
				return errors.Unwrap(err)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.call(t)
			if got == nil {
				t.Fatal("the boundary returned no error")
			}
			if got.Error() != tc.want {
				t.Errorf("reduced error = %q, want the fixed reason %q", got, tc.want)
			}
			if strings.Contains(got.Error(), operand) {
				t.Errorf("reduced error = %q, renders the operand", got)
			}
		})
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// pathErrorBody fails its read with the path it was reading, as a file-backed
// body does.
type pathErrorBody struct{}

func (pathErrorBody) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: "/var/spool/" + operand, Err: io.ErrUnexpectedEOF}
}

func (pathErrorBody) Close() error { return nil }

// retrieveError is a third-party transport's own error type, shaped like
// golang.org/x/oauth2's *RetrieveError: it renders the token endpoint's
// response body and wraps nothing, so no link of its chain is one this
// package recognises.
type retrieveError struct{ body string }

func (e *retrieveError) Error() string {
	return "oauth2: cannot fetch token: 400 Bad Request\nResponse: " + e.body
}

// A typed error a round tripper returns renders the opaque class like any
// other text this package did not write, and errors.As still reaches it for
// the fields a caller reads.
func TestLogSafeError_a_round_trippers_own_typed_error(t *testing.T) {
	t.Parallel()
	cause := &retrieveError{body: operand}
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, cause
	})}
	got := reduceGet(t, client, "https://host.example/x")
	if got.Error() != classTransport {
		t.Errorf("LogSafeError(a transport's own error) = %q, want the opaque class %q", got, classTransport)
	}
	if strings.Contains(got.Error(), operand) {
		t.Errorf("LogSafeError(a transport's own error) = %q, renders the endpoint's response body", got)
	}
	var retrieve *retrieveError
	if !errors.As(got, &retrieve) || retrieve != cause {
		t.Errorf("errors.As reached %v, want the transport's own error", retrieve)
	}
}

// A classified error keeps the identity of the cause its class replaced, so
// errors.Is, errors.As and CauseOf answer what they answered before, while no
// rendering of it reaches the cause's text.
func TestDiagError_keeps_identity_without_rendering(t *testing.T) {
	t.Parallel()
	cause := &fs.PathError{Op: "read", Path: "/var/spool/" + operand, Err: context.DeadlineExceeded}
	reduced := LogSafeError(&url.Error{Op: "Get", URL: "https://host.example/x", Err: cause})
	if got := reduced.Error(); got != "file operation failed" {
		t.Errorf("reduced = %q, want the fixed reason", got)
	}
	if got := fmt.Sprintf("%v|%+v|%s", reduced, reduced, reduced); strings.Contains(got, operand) {
		t.Errorf("fmt renderings = %q, carry the path", got)
	}
	if !errors.Is(reduced, context.DeadlineExceeded) {
		t.Error("errors.Is no longer reaches the cause's sentinel")
	}
	if pathErr, ok := errors.AsType[*fs.PathError](reduced); ok {
		t.Errorf("errors.As reached %v, want the path-bearing error out of reach", pathErr)
	}
	if got := CauseOf(reduced); got != CauseTimeout {
		t.Errorf("CauseOf(reduced) = %v, want %v", got, CauseTimeout)
	}
}

// A mark over an unknown error is descended rather than trusted: the mark
// renders whatever it wraps, so the class replaces the text under it and the
// mark itself survives for IsPermanent.
func TestTransportBoundary_descends_a_mark(t *testing.T) {
	t.Parallel()
	leaf := errors.New(operand)
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, Permanent(leaf)
	})}
	got := reduceGet(t, client, "https://host.example/x")
	if got.Error() != classTransport {
		t.Errorf("reduced error = %q, want the opaque class %q", got, classTransport)
	}
	if rendered := fmt.Sprintf("%v|%+v|%#v", got, got, got); strings.Contains(rendered, operand) {
		t.Errorf("renderings = %q, carry the marked error's text", rendered)
	}
	if !IsPermanent(got) {
		t.Error("the Permanent mark did not survive the classification")
	}
	if !errors.Is(got, leaf) {
		t.Error("errors.Is no longer reaches the marked cause")
	}
}

// eofRenderer renders one of the allowlisted texts through Error and the
// operand through every other renderer, as a transport's own error type
// holding a response body can.
type eofRenderer struct{ body string }

func (eofRenderer) Error() string { return io.EOF.Error() }

func (e eofRenderer) Format(f fmt.State, _ rune) { io.WriteString(f, "EOF: "+e.body) }

func (e eofRenderer) LogValue() slog.Value { return slog.StringValue(e.body) }

func (e eofRenderer) GoString() string { return "eofRenderer{" + e.body + "}" }

// A foreign type's words are never kept, even when its Error says EOF and only
// its Format, LogValue or GoString says more.
func TestLogSafeError_a_foreign_renderer_with_fixed_looking_text(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, eofRenderer{body: operand}
	})}
	got := reduceGet(t, client, "https://host.example/x")
	if got.Error() != classTransport {
		t.Errorf("reduced error = %q, want the opaque class %q", got, classTransport)
	}
	rendered := fmt.Sprintf("%v|%+v|%#v|%s", got, got, got, slogRender(t, got))
	if strings.Contains(rendered, operand) {
		t.Errorf("renderings = %q, carry what the foreign renderer added", rendered)
	}
	var foreign eofRenderer
	if !errors.As(got, &foreign) || foreign.body != operand {
		t.Errorf("errors.As reached %+v, want the transport's own value", foreign)
	}
}

// slogRender returns err as the standard text handler encodes it, which reads
// an error's LogValue when it has one.
func slogRender(t *testing.T, err error) string {
	t.Helper()
	var buf strings.Builder
	slog.New(slog.NewTextHandler(&buf, nil)).Error("x", "error", err)
	return buf.String()
}

// A classification keeps nothing of its cause in its own structural output,
// which is what a %#v of a diagnostic, or of a value copy, would otherwise
// print.
func TestDiagError_structural_rendering_holds_no_cause(t *testing.T) {
	t.Parallel()
	got := LogSafeError(&url.Error{Op: "Get", URL: "https://host.example/x", Err: textproto.ProtocolError(operand)})
	rendered := fmt.Sprintf("%#v|%+v", got, got)
	if strings.Contains(rendered, operand) {
		t.Errorf("structural renderings = %q, carry the peer's text", rendered)
	}
	if got.Error() != "malformed response header" {
		t.Errorf("reduced error = %q, want the fixed reason", got)
	}
}

// An uncomparable error, such as go/scanner's slice-typed ErrorList, is
// reduced without comparing two of them: == on two values of one
// uncomparable type panics.
func TestLogSafeError_an_uncomparable_error_is_reduced(t *testing.T) {
	t.Parallel()
	list := scanner.ErrorList{&scanner.Error{Pos: token.Position{Filename: operand}, Msg: operand}}
	for _, tc := range []struct {
		name string
		in   error
	}{
		{"under a mark", MarkTransient(list)},
		{"a join branch", errors.Join(io.EOF, list)},
		{"under a mark over a join", MarkTransient(errors.Join(list, io.EOF))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := LogSafeError(tc.in); got == nil {
				t.Error("LogSafeError returned nil for a non-nil error")
			}
		})
	}
}

// A join under a wrapper renders its branches, each by its class, and the
// wrapper's own words are dropped.
func TestLogSafeError_a_wrapper_over_a_join(t *testing.T) {
	t.Parallel()
	joined := errors.Join(io.EOF, textproto.ProtocolError(operand))
	got := LogSafeError(fmt.Errorf("read: %w", joined))
	if got.Error() != "EOF\nmalformed response header" {
		t.Errorf("reduced error = %q, want each branch by class without the wrapper's words", got)
	}
	if strings.Contains(got.Error(), operand) {
		t.Errorf("reduced error = %q, renders the branch's operand", got)
	}
	if !errors.Is(got, io.EOF) {
		t.Error("errors.Is no longer reaches the join's other branch")
	}
}

// An observer reads each attempt's error as the reduction renders it, so a
// transport's own text reaches no record a caller keeps.
func TestObserver_attempt_error_is_classified(t *testing.T) {
	t.Parallel()
	var attempts []Attempt
	rt := NewRetryRoundTripper(roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(operand)
	}), TransportConfig{
		MaxAttempts: 1,
		Observer:    Observer{Attempt: func(a Attempt) { attempts = append(attempts, a) }},
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://host.example/x", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequestWithContext() error = %v", err)
	}
	resp, rtErr := rt.RoundTrip(req) //nolint:bodyclose // the error path returns no response
	if resp != nil {
		DrainClose(resp.Body)
	}
	if rtErr == nil {
		t.Fatal("RoundTrip returned no error")
	}
	if len(attempts) != 1 {
		t.Fatalf("observed %d attempts, want 1", len(attempts))
	}
	rendered := fmt.Sprintf("%v|%+v|%#v", attempts[0].Err, attempts[0].Err, attempts[0].Err)
	if strings.Contains(rendered, operand) {
		t.Errorf("Attempt.Err renderings = %q, carry the transport's own text", rendered)
	}
	if attempts[0].Err.Error() != classTransport {
		t.Errorf("Attempt.Err = %q, want the opaque class %q", attempts[0].Err, classTransport)
	}
}
