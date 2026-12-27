package httpclient

import (
	"bytes"
	"crypto/tls"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// CleartextCredentialRisk reports whether a key sent to u would cross a network
// unencrypted: u is http, and its host is neither this machine, as a container names
// it too, nor a name without a dot, such as another container's. It looks at the address alone, not at a proxy on the way.
// It is for one warning at the start, which names the setting and what is sent.
func CleartextCredentialRisk(u *url.URL) bool {
	if u == nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		return !ip.IsLoopback() && !ip.IsUnspecified()
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return strings.Contains(host, ".") && host != "host.docker.internal" && host != "host.containers.internal"
}

// CredentialConfig is what [CredentialTransport] can change. Its zero value works.
type CredentialConfig struct {
	// Proxy is [WithProxy]'s function. Nil dials every host direct.
	Proxy func(*http.Request) (*url.URL, error)
	// CAPEM holds the only certificates to trust, as for [CATransport]. Nil trusts
	// the system's.
	CAPEM []byte
	// HeaderTimeout bounds the wait for an answer's headers. Zero means no bound of
	// its own.
	HeaderTimeout time.Duration
	// MaxIdlePerHost is how many idle HTTP/1.1 connections to one host are kept. Zero
	// means net/http's default, and below zero none.
	MaxIdlePerHost int
}

// CredentialTransport returns a [Transport] for requests that carry a key. It speaks
// TLS 1.2 or later. While Go's HTTP/2 debug log is on, or cannot be ruled out, it
// speaks HTTP/1.1 only, because that log prints every header of a request, the key
// included. Do not turn HTTP/2 on again, as golang.org/x/net/http2's
// ConfigureTransport does. [ErrNoCertsInPEM] is its only error.
func CredentialTransport(cfg CredentialConfig) (*http.Transport, error) {
	t := Transport(WithProxy(cfg.Proxy))
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAPEM != nil {
		pool, err := CertPool(cfg.CAPEM)
		if err != nil {
			return nil, err
		}
		t.TLSClientConfig.RootCAs = pool
	}
	t.ResponseHeaderTimeout = cfg.HeaderTimeout
	t.MaxIdleConnsPerHost = cfg.MaxIdlePerHost
	if http2MayLog() {
		t.Protocols = new(http.Protocols)
		t.Protocols.SetHTTP1(true)
	}
	return t, nil
}

// http2MayLog reads GODEBUG as the process was started with it: net/http decides on
// its HTTP/2 log once, before this package can look, and a later os.Setenv changes
// what os.Getenv answers but not that decision.
var http2MayLog = sync.OnceValue(func() bool {
	env, err := os.ReadFile("/proc/self/environ")
	if err != nil {
		return true
	}
	for entry := range bytes.SplitSeq(env, []byte{0}) {
		if v, ok := bytes.CutPrefix(entry, []byte("GODEBUG=")); ok && logsHTTP2(string(v)) {
			return true
		}
	}
	return logsHTTP2(os.Getenv("GODEBUG"))
})

// logsHTTP2 reads a GODEBUG value as net/http's HTTP/2 does.
func logsHTTP2(godebug string) bool {
	return strings.Contains(godebug, "http2debug=1") || strings.Contains(godebug, "http2debug=2")
}
