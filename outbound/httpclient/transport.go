package httpclient

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// New returns a client with its own [Transport], the timeout for one request
// from its start to the last byte of the body, and [DefaultRedirectPolicy].
func New(timeout time.Duration, opts ...TransportOption) *http.Client {
	return &http.Client{Transport: Transport(opts...), Timeout: timeout, CheckRedirect: DefaultRedirectPolicy}
}

// Transport returns a new transport with the settings of http.DefaultTransport,
// less its proxy from the environment: without [WithProxy] it connects directly.
// It is not a copy of that global, which any package can change.
func Transport(opts ...TransportOption) *http.Transport {
	t := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	for _, o := range opts {
		if o != nil {
			o(t)
		}
	}
	return t
}

// ErrNoCertsInPEM means a CA file or its content holds no certificate.
var ErrNoCertsInPEM = errors.New("no PEM certificate in it")

// CATransport is [Transport] for a server with a private CA: it trusts the
// certificates in pem and no other, so a server with a public certificate is
// refused too. A pem without a certificate gives [ErrNoCertsInPEM].
func CATransport(pem []byte, opts ...TransportOption) (*http.Transport, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, ErrNoCertsInPEM
	}
	t := Transport(opts...)
	t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return t, nil
}

// maxCAFile is more than four times a file with all public CAs.
const maxCAFile = 1 << 20

// ReadCAFile reads the CA file at the path that the app's setting names, for
// [CATransport]: a regular file of at most 1 MiB with a certificate in it. Its
// error names the setting, the path and what is wrong.
func ReadCAFile(setting, path string) ([]byte, error) {
	pem, err := filesafe.ReadFile(path, maxCAFile)
	if err == nil && !x509.NewCertPool().AppendCertsFromPEM(pem) {
		err = fmt.Errorf("%s: %w", path, ErrNoCertsInPEM)
	}
	if err != nil {
		return nil, fmt.Errorf("setting %s: %w", setting, err)
	}
	return pem, nil
}
