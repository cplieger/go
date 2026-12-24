package httpclient

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient/certtest"
)

func TestCertPool(t *testing.T) {
	t.Run("the pool holds the given CA and no other anchor", func(t *testing.T) {
		caPEM := certtest.SelfSignedCA(t)
		pool, err := CertPool(caPEM)
		if err != nil {
			t.Fatalf("CertPool: %v", err)
		}
		want := x509.NewCertPool()
		want.AddCert(parseCert(t, caPEM))
		if !pool.Equal(want) {
			t.Error("the pool is not exactly the given CA")
		}
	})

	t.Run("no certs is a loud error", func(t *testing.T) {
		for _, bad := range [][]byte{nil, {}, []byte("not a pem"), []byte("-----BEGIN CERTIFICATE-----\nnonsense\n-----END CERTIFICATE-----\n")} {
			pool, err := CertPool(bad)
			if !errors.Is(err, ErrNoCertsInPEM) {
				t.Errorf("CertPool(%q) err = %v, want ErrNoCertsInPEM", bad, err)
			}
			if pool != nil {
				t.Errorf("CertPool(%q) pool = non-nil, want nil on error", bad)
			}
		}
	})

	t.Run("a junk block between two certificates is skipped", func(t *testing.T) {
		first, second := certtest.SelfSignedCA(t), certtest.SelfSignedCA(t)
		mixed := slices.Concat(first, []byte("\n-----BEGIN CERTIFICATE-----\nnotvalidbase64\n-----END CERTIFICATE-----\n"), second)
		pool, err := CertPool(mixed)
		if err != nil {
			t.Fatalf("CertPool: %v", err)
		}
		want := x509.NewCertPool()
		want.AddCert(parseCert(t, first))
		want.AddCert(parseCert(t, second))
		if !pool.Equal(want) {
			t.Error("the pool is not exactly the two certificates")
		}
	})
}

func TestCATransport(t *testing.T) {
	t.Run("pins CA with verification on and TLS 1.2 floor", func(t *testing.T) {
		tr, err := CATransport(certtest.SelfSignedCA(t))
		if err != nil {
			t.Fatalf("CATransport: %v", err)
		}
		if tr.TLSClientConfig == nil {
			t.Fatal("TLSClientConfig is nil")
		}
		if tr.TLSClientConfig.RootCAs == nil {
			t.Error("RootCAs not set")
		}
		if tr.TLSClientConfig.InsecureSkipVerify {
			t.Error("InsecureSkipVerify must never be set")
		}
		if tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
			t.Errorf("MinVersion = %#x, want TLS 1.2 (%#x)", tr.TLSClientConfig.MinVersion, tls.VersionTLS12)
		}
		// A bare &http.Transport{} has no idle timeout; baseTransport's is 90s.
		if tr.IdleConnTimeout != 90*time.Second {
			t.Errorf("IdleConnTimeout = %v; transport was not built from baseTransport", tr.IdleConnTimeout)
		}
	})

	t.Run("no certs is a loud error", func(t *testing.T) {
		tr, err := CATransport([]byte("garbage"))
		if !errors.Is(err, ErrNoCertsInPEM) {
			t.Errorf("err = %v, want ErrNoCertsInPEM", err)
		}
		if tr != nil {
			t.Error("transport non-nil on error")
		}
	})
}

// TestCATransport_verification is the end-to-end check: a transport pinning the
// server's CA connects; a transport pinning a DIFFERENT CA is rejected by TLS
// verification (proving the pin is enforced, not bypassed).
func TestCATransport_verification(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	serverCAPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})

	trusting, err := CATransport(serverCAPEM)
	if err != nil {
		t.Fatalf("CATransport(serverCA): %v", err)
	}
	resp, err := (&http.Client{Transport: trusting, Timeout: 5 * time.Second}).Get(srv.URL)
	if err != nil {
		t.Fatalf("request with pinned server CA failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status = %d, want 204", resp.StatusCode)
	}

	// A transport pinning an unrelated CA must reject the server with a
	// certificate/authority error, proving the pin is enforced, not bypassed.
	wrong, err := CATransport(certtest.SelfSignedCA(t))
	if err != nil {
		t.Fatalf("CATransport(wrongCA): %v", err)
	}
	badResp, err := (&http.Client{Transport: wrong, Timeout: 5 * time.Second}).Get(srv.URL)
	if err == nil {
		badResp.Body.Close()
		t.Fatal("request with an unpinned CA succeeded; TLS verification was not enforced")
	}
	var unknownAuthority x509.UnknownAuthorityError
	if !errors.As(err, &unknownAuthority) && !strings.Contains(err.Error(), "certificate") {
		t.Errorf("expected a certificate verification error, got: %v", err)
	}
}

// parseCert parses the one certificate in pemBytes.
func parseCert(t *testing.T, pemBytes []byte) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		t.Fatal("no PEM block")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func FuzzCertPool(f *testing.F) {
	f.Add(certtest.SelfSignedCA(f))
	f.Add([]byte(""))
	f.Add([]byte("garbage"))
	f.Add([]byte("-----BEGIN CERTIFICATE-----\nnotbase64\n-----END CERTIFICATE-----\n"))
	f.Fuzz(func(t *testing.T, pemBytes []byte) {
		pool, err := CertPool(pemBytes)
		// The ballot's reference: the standard library's PEM loading into a
		// fresh pool.
		ref := x509.NewCertPool()
		if !ref.AppendCertsFromPEM(pemBytes) {
			if pool != nil || !errors.Is(err, ErrNoCertsInPEM) {
				t.Fatalf("CertPool = (%v, %v), want (nil, ErrNoCertsInPEM)", pool, err)
			}
			return
		}
		if err != nil || !pool.Equal(ref) {
			t.Fatalf("CertPool = (%v, %v), want the reference pool", pool, err)
		}
	})
}

// Transport returns a new transport on each call, so tuning one leaves every
// other client's transport alone.
func TestTransport_returns_a_new_transport_each_call(t *testing.T) {
	t.Parallel()
	a, b := Transport(), Transport()
	if a == b {
		t.Fatal("two Transport calls returned the same transport")
	}
	a.ResponseHeaderTimeout = 123 * time.Second
	if b.ResponseHeaderTimeout != 0 {
		t.Errorf("tuning one transport set another's ResponseHeaderTimeout to %v", b.ResponseHeaderTimeout)
	}
}
