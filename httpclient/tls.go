package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"strconv"
	"syscall"

	"github.com/cplieger/go/core/filesafe"
)

// ErrNoCertsInPEM reports PEM data holding no certificate that parses.
var ErrNoCertsInPEM = errors.New("httpclient: no PEM-encoded certificates found")

// CertPool returns a fresh pool holding the certificates in pem that parse,
// skipping a block that does not, with no other anchor, for a tls.Config of
// your own, such as one that presents a client certificate. With none it
// returns a nil pool and ErrNoCertsInPEM: check the error before setting
// RootCAs, since a nil RootCAs trusts the system roots. CATransport uses the
// same pool.
func CertPool(pem []byte) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, ErrNoCertsInPEM
	}
	return pool, nil
}

// Transport returns a new transport with net/http's DefaultTransport
// settings, never read from http.DefaultTransport, dialing direct unless opts
// carry [WithProxy]; a nil option is skipped. With the getter it installs,
// it and every Clone ignore ProxyConnectHeader: a CONNECT carries only
// net/http's own headers and the chosen proxy URL's login. Its CONNECT typing
// survives [WithDialContext] or a DialContext delegating to the returned one,
// not a replaced DialContext or GetProxyConnectHeader. A request deadline
// under the 59-second bound ends untyped: net/http dials apart from the request's context.
func Transport(opts ...TransportOption) *http.Transport {
	t := baseTransport()
	t.DialContext = markOwnTimeout(t.DialContext)
	for _, o := range opts {
		if o != nil {
			o.applyTransport(t)
		}
	}
	// After the options, so a WithDialContext dialer sits under the typing.
	markConnect(t)
	return t
}

// CATransport returns [Transport]'s transport with opts and a TLS config
// trusting ONLY the CA certificates in pem, with a TLS 1.2 minimum and
// verification on. A host not chaining to those CAs is rejected, public-CA
// hosts included. It returns ErrNoCertsInPEM when pem yields no certificate.
func CATransport(pem []byte, opts ...TransportOption) (*http.Transport, error) {
	pool, err := CertPool(pem)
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

// caFileMaxBytes caps ReadCAFile; a full public CA bundle is about 220 KB.
const caFileMaxBytes = 1 << 20

// ReadCAFile reads the CA file at path, named by the caller's setting (an
// environment variable or flag name), for [CATransport] or a client
// library's CA option. It reads at most 1 MiB from a regular file at an
// absolute path, and refuses a file holding no PEM certificate with an error
// matching ErrNoCertsInPEM. An error's text is the setting and a fixed
// reason, never the path or the file's content, and nothing in its chain
// holds the path; a failed open or read keeps the OS errno for errors.Is.
func ReadCAFile(setting, path string) ([]byte, error) {
	pemBytes, err := filesafe.ReadBounded(context.Background(), path, caFileMaxBytes)
	if err != nil {
		reason, cause := caFileReason(err)
		return nil, &caFileError{setting: setting, reason: reason, cause: cause}
	}
	if _, err := CertPool(pemBytes); err != nil {
		return nil, &caFileError{setting: setting, reason: "the CA file holds no PEM certificate", cause: err}
	}
	return pemBytes, nil
}

// caFileReason maps a ReadBounded failure to a fixed reason and the one
// path-free cause kept in the chain: filesafe's errors hold the path.
func caFileReason(err error) (string, error) {
	switch {
	case errors.Is(err, filesafe.ErrEmptyPath), errors.Is(err, filesafe.ErrUnsafePath):
		return "the CA file path is not a valid absolute path", nil
	case errors.Is(err, filesafe.ErrFileTooLarge):
		return "the CA file is larger than " + strconv.Itoa(caFileMaxBytes>>20) + " MiB", nil
	case errors.Is(err, filesafe.ErrNotRegular):
		return "the CA file is not a regular file", nil
	}
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return "cannot read the CA file: " + errno.Error(), errno
	}
	return "cannot read the CA file", nil
}

type caFileError struct {
	cause   error
	setting string
	reason  string
}

func (e *caFileError) Error() string { return e.setting + ": " + e.reason }

func (e *caFileError) Unwrap() error { return e.cause }
