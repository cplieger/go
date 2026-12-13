package httpclient

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
)

// ErrNoCertsInPEM is returned by CATransport when the supplied PEM data
// contains no parseable certificates. A misconfigured or empty CA file
// therefore fails loudly rather than silently producing a transport that
// trusts nothing (which would reject every connection with an opaque error).
var ErrNoCertsInPEM = errors.New("httpclient: no PEM-encoded certificates found")

// caCertPool builds an *x509.CertPool trusting ONLY the CA certificate(s) in
// pem (pinning — the pool holds no other anchors). It returns ErrNoCertsInPEM
// when pem yields no certificates, so an empty or malformed cert file is a
// loud error rather than a silently-empty pool. It is the internal primitive
// CATransport is built on.
func caCertPool(pem []byte) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, ErrNoCertsInPEM
	}
	return pool, nil
}

// Transport returns a new transport for the caller to tune, with net/http's
// DefaultTransport settings (pooling, dial and keep-alive timeouts, HTTP/2).
// It never reads http.DefaultTransport, so no change another package makes to
// that global reaches it. It dials every host direct unless opts carry
// [WithProxy]; a nil option is skipped.
func Transport(opts ...TransportOption) *http.Transport {
	t := baseTransport()
	markConnect(t)
	for _, o := range opts {
		if o != nil {
			o.applyTransport(t)
		}
	}
	return t
}

// CATransport returns [Transport]'s transport with opts and a TLS config
// trusting ONLY the CA certificates in pem, with a TLS 1.2 minimum and
// verification on. A host not chaining to those CAs is rejected, public-CA
// hosts included. It returns ErrNoCertsInPEM when pem yields no certificate.
func CATransport(pem []byte, opts ...TransportOption) (*http.Transport, error) {
	pool, err := caCertPool(pem)
	if err != nil {
		return nil, err
	}
	tr := Transport(opts...)
	tr.TLSClientConfig = &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}
	return tr, nil
}
