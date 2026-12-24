package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"syscall"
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
var ErrNoCertsInPEM = errors.New("httpclient: no PEM-encoded certificates found")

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

// ReadCAFile reads the CA file at the absolute path that the app's setting
// names, for [CATransport]. It takes a regular file of at most 1 MiB with a
// certificate in it. Its error names the setting and what is wrong, never the
// path, and keeps the system's errno and [ErrNoCertsInPEM] for errors.Is.
func ReadCAFile(setting, path string) ([]byte, error) {
	pem, err := filesafe.ReadBounded(context.Background(), path, maxCAFile)
	refused := func(why string, cause error) ([]byte, error) {
		return nil, &settingError{text: setting + ": " + why, cause: cause}
	}
	errno, hasErrno := errors.AsType[syscall.Errno](err)
	switch {
	case errors.Is(err, filesafe.ErrEmptyPath), errors.Is(err, filesafe.ErrUnsafePath):
		return refused("the CA file path is not a valid absolute path", nil)
	case errors.Is(err, filesafe.ErrFileTooLarge):
		return refused("the CA file is larger than 1 MiB", nil)
	case errors.Is(err, filesafe.ErrNotRegular):
		return refused("the CA file is not a regular file", nil)
	case hasErrno:
		return refused("cannot read the CA file: "+errno.Error(), errno)
	case err != nil:
		return refused("cannot read the CA file", nil)
	case !x509.NewCertPool().AppendCertsFromPEM(pem):
		return refused("the CA file holds no PEM certificate", ErrNoCertsInPEM)
	}
	return pem, nil
}
