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

// CloneDefaultTransport returns a private clone of http.DefaultTransport for
// the caller to tune without reconfiguring every other client in the
// process. It keeps the pooling, timeouts and HTTP/2 negotiation and clears
// Proxy, so it dials every host direct unless opts carry [WithProxy]. It
// returns an error when http.DefaultTransport is not an *http.Transport,
// because a wrapping RoundTripper has no concrete transport to clone.
func CloneDefaultTransport(opts ...TransportOption) (*http.Transport, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("httpclient: http.DefaultTransport is not *http.Transport")
	}
	return configureTransport(base.Clone(), opts), nil
}

// CATransport returns [CloneDefaultTransport]'s transport with opts and a
// fresh TLS config trusting ONLY the CA certificates in pem, with a TLS 1.2
// minimum and verification on: no TLS setting of http.DefaultTransport is
// carried over. A host not chaining to those CAs is rejected, public-CA
// hosts included. It returns ErrNoCertsInPEM when pem yields no certificate,
// and CloneDefaultTransport's error otherwise.
func CATransport(pem []byte, opts ...TransportOption) (*http.Transport, error) {
	pool, err := caCertPool(pem)
	if err != nil {
		return nil, err
	}
	tr, err := CloneDefaultTransport(opts...)
	if err != nil {
		return nil, err
	}
	// Install a FRESH TLS config rather than inheriting the cloned base's. This
	// guarantees the documented trust posture — verification on, no inherited
	// InsecureSkipVerify or accept-all VerifyPeerCertificate/VerifyConnection
	// hook — regardless of any global mutation of http.DefaultTransport's TLS
	// config. ForceAttemptHTTP2 (preserved by the clone) keeps HTTP/2 working
	// without needing to carry NextProtos across.
	tr.TLSClientConfig = &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}
	return tr, nil
}
