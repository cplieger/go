package httpclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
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
	if got.Error() != unknownFailure {
		t.Errorf("LogSafeError(proxy refusal) = %q, want the opaque class %q", got, unknownFailure)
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
	if got.Error() != unknownFailure {
		t.Errorf("LogSafeError(bad SAN) = %q, want %q", got, unknownFailure)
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
	if got.Error() != "the server ended the HTTP/2 stream or connection" {
		t.Errorf("LogSafeError(malformed h2 header) = %q, want %q", got, "the server ended the HTTP/2 stream or connection")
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
