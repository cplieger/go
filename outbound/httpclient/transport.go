package httpclient

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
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

// WithHeaderTimeout gives up on a server that has not begun its answer after d,
// so that a dead one is noticed before the time for a long answer is over.
func WithHeaderTimeout(d time.Duration) TransportOption {
	return func(t *http.Transport) { t.ResponseHeaderTimeout = d }
}

const secure = "https"

// Unencrypted reports whether a request to u crosses a network unencrypted: http
// to anything but this machine or a container beside it.
func Unencrypted(u *url.URL) bool {
	host := u.Hostname()
	if u.Scheme == secure || host == "localhost" {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return !ip.Unmap().IsLoopback()
	}
	return strings.Contains(host, ".")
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
// [CATransport]: a regular file of at most 1 MiB with a certificate in it, at a
// path from the root on. Its error names the setting and what is wrong, never
// the path: somebody may have put a key into the wrong setting.
func ReadCAFile(setting, path string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("setting %s: it is no path that begins with /", setting)
	}
	path, err := filepath.EvalSymlinks(path) // /etc/ssl/certs is full of links
	var pem []byte
	if err == nil {
		pem, err = filesafe.ReadFile(path, maxCAFile)
	}
	if err == nil && !x509.NewCertPool().AppendCertsFromPEM(pem) {
		err = ErrNoCertsInPEM
	}
	if p, ok := errors.AsType[*fs.PathError](err); ok {
		err = p.Err
	}
	if err != nil {
		return nil, fmt.Errorf("setting %s: its file cannot be used: %w", setting, err)
	}
	return pem, nil
}
