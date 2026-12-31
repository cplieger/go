package httpclient

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"syscall"
)

// Describe says why a call failed in one sentence for a person, such as "Nothing
// answers at the server's address and port.", and "" for nil. The sentence is fixed: it
// holds no name, no address and no text of the other side, so it can stand on a
// page and in a log. A status code and the name of the server are yours to add.
//
// An error in err's tree that has a method Describe() string speaks for itself,
// the outermost first, as those of this package and of ssrf do. For a type of
// your own the promise holds as far as its method keeps it.
func Describe(err error) string {
	if err == nil {
		return ""
	}
	c := newCapture(true)
	f := c.read(err).f
	if f.has(canceledBit) {
		return "The call was stopped before it ended."
	}
	rec, trip := c.record(), false
	for at := range rec.places {
		s := rec.placed(at)
		if s == nil {
			continue
		}
		if words := rec.wordsAt(at, s); words != "" {
			return words
		}
		trip = trip || s.kind == kURL
	}
	switch cause := f.cause(); {
	case f.found&foundSocket != 0 && socketSays[f.errno.v][1] != "":
		return socketSays[f.errno.v][1]
	case cause != CauseUnknown:
		return cause.Describe()
	case f.errno.ok, f.has(noRouteBits):
		return systemSentence(f)
	case f.has(closedBits), trip && f.has(eofBit):
		return CauseReset.Describe()
	case f.has(eofBit): // of who read the body
		return "The answer is empty, or it broke off."
	}
	return CauseUnknown.Describe()
}

var (
	noWay  = [2]string{"unreachable", noRoute}
	noRoom = "This machine has no room for one more connection."
)

// systemSays are the words and the sentences for what the system answers to a call, where no
// Cause has them.
var systemSays = map[syscall.Errno][2]string{
	syscall.EHOSTUNREACH:    noWay,
	syscall.ENETUNREACH:     noWay,
	syscall.EHOSTDOWN:       noWay,
	syscall.ENETDOWN:        noWay,
	syscall.EPERM:           {"not_permitted", "This machine does not allow the connection. A firewall on it can be the reason."},
	syscall.EACCES:          {"permission_denied", "This machine does not allow the connection. A security rule for the app can be the reason."},
	syscall.EADDRNOTAVAIL:   {"no_local_address", "This machine has no address or port left to call the server from. An IPv6 server needs a machine with IPv6."},
	syscall.EAFNOSUPPORT:    {"address_family", "This machine cannot use the server's kind of address."},
	syscall.EPROTONOSUPPORT: {"address_family", "This machine cannot use the server's kind of address."},
	syscall.EMFILE:          {"too_many_open_files", noRoom},
	syscall.ENFILE:          {"too_many_open_files", noRoom},
	syscall.ENOBUFS:         {"no_buffer_space", noRoom},
	syscall.ENOMEM:          {"no_buffer_space", noRoom},
	syscall.ECONNABORTED:    {"aborted", causeSentences[CauseReset]},
}

// socketSays are those of a call to a socket file.
var socketSays = map[syscall.Errno][2]string{
	syscall.EACCES:       {"permission_denied", "The app may not open the socket: its owner or group is another."},
	syscall.ENOENT:       {"not_found", "The socket is not there."},
	syscall.ECONNREFUSED: {"refused", "Nothing answers at the socket."},
}

const noRoute = "The server's machine cannot be reached over the network."

// systemWord is the word for the log. An errno without one of its own has none: it is often
// that of a file or a port, in a line about no call at all.
func systemWord(f facts) string {
	switch {
	case f.has(noRouteBits):
		return noWay[0]
	case f.found&foundSocket != 0 && socketSays[f.errno.v][0] != "":
		return socketSays[f.errno.v][0]
	case f.errno.ok:
		return systemSays[f.errno.v][0]
	}
	return ""
}

// systemSentence is the sentence for a person. Of an errno without one of its own it has the
// system's words, which name nothing.
func systemSentence(f facts) string {
	switch says, ok := systemSays[f.errno.v]; {
	case f.has(noRouteBits): // before an errno that stands beside it
		return noRoute
	case ok:
		return says[1]
	}
	return "The request failed: " + f.errno.v.Error() + "."
}

// closedBits are a connection that is closed already, which [CauseOf] gives no name.
var closedBits = sentinelBits(io.ErrClosedPipe, net.ErrClosed)

// wordsAt is what s, the value at place at, says of the failure by itself, "" for
// nothing.
func (r *record) wordsAt(at int, s *sample) string {
	switch {
	case s.kind == kOp && s.reason.ok:
		return r.tunnelError(at).Describe()
	case s.kind == kOp && s.label == opRemoteError:
		return alertWords(r.valueAt(onlyKid(&r.places[at])))
	case s.kind == kDNS:
		return dnsWords(s.dns)
	case s.kind == kTLS, s.v == http.ErrSchemeMismatch: //nolint:errorlint // identity: each value of the tree has a place of its own
		return tlsWords(s.v)
	case s.kind == kForeign:
		if words := foreignWords(s.v); words != "" {
			return words
		}
	}
	var words string
	if d, ok := s.v.(interface{ Describe() string }); ok {
		_, _ = asked(func() bool { words = d.Describe(); return true })
	}
	return words
}

// foreignWords is what err says when it is one of net/http's that have no type of their
// own, and "" for any other.
func foreignWords(err error) string {
	switch text := textOf(err); {
	case brokeOff(err):
		return CauseReset.Describe()
	case strings.HasPrefix(text, badLocation):
		return "The server points to an address that is not valid."
	case notHTTP(err):
		return "The server's answer is not valid HTTP."
	case strings.HasPrefix(text, headersTooLarge):
		return CauseTooLarge.Describe()
	}
	return ""
}

// brokeOffTexts are net/http's errors for a connection that ended under a call. It
// exports neither the values nor the HTTP/2 types brokeOff knows by their names.
var brokeOffTexts = []string{"http: server closed idle connection", "http2: client connection lost", "http2: client conn is closed"}

func brokeOff(err error) bool {
	t := reflect.TypeOf(err)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.PkgPath() == http2Pkg && (t.Name() == "StreamError" || t.Name() == "GoAwayError") {
		return true
	}
	return slices.Contains(brokeOffTexts, textOf(err))
}

// badLocation begins net/http's error for a redirect whose address it cannot parse.
const badLocation = `failed to parse Location header "`

// headersTooLarge begins net/http's error for an answer whose header is over the
// transport's limit.
const headersTooLarge = "net/http: server response headers exceeded "

// notHTTPTexts begin the errors of net/http and its chunk reader for an answer they
// cannot read. Neither exports a value or a type for them.
var notHTTPTexts = []string{
	"malformed HTTP response ", "malformed HTTP status code ", "malformed HTTP version ",
	"bad Content-Length ", "invalid empty Content-Length ", "invalid Trailer key ", "bad trailer key ",
	"malformed chunked encoding", "invalid byte in chunk length", "http chunk length too large",
}

func notHTTP(err error) bool {
	switch labelOf(err) {
	case labelHeader, labelEncoding, labelHTTP2Header:
		return true
	}
	text := textOf(err)
	return slices.ContainsFunc(notHTTPTexts, func(start string) bool { return strings.HasPrefix(text, start) })
}

// textOf is err's own text, "" when its method panics.
func textOf(err error) string {
	var text string
	_, _ = asked(func() bool { text = err.Error(); return true })
	return text
}

// dnsWords tells the name that is wrong from the name server that is away. The
// answers are a *net.DNSError's IsTimeout, IsTemporary and IsNotFound.
func dnsWords(is [3]bool) string {
	switch {
	case is[0]:
		return "The name server did not answer in time."
	case is[2]:
		return "The server's name leads to no address."
	case is[1]:
		return "The name server could not look up the server's name."
	}
	return CauseDNS.Describe()
}

const plainHTTP = "The server answers in plain HTTP where HTTPS is expected."

func tlsWords(err error) string {
	switch e := err.(type) { //nolint:errorlint // the walk has a place for each value of the tree
	case x509.UnknownAuthorityError:
		return "The server's certificate comes from an authority that this app does not trust."
	case x509.HostnameError:
		if c := e.Certificate; c != nil && len(c.DNSNames)+len(c.IPAddresses) == 0 {
			return "The server's certificate has no list of names (SAN), and needs one."
		}
		return "The server's certificate is for another name."
	case x509.CertificateInvalidError:
		if e.Reason == x509.Expired {
			return "The server's certificate has expired, or is not valid yet."
		}
		return "The server's certificate is not valid."
	case tls.RecordHeaderError:
		if string(e.RecordHeader[:]) != "HTTP/" {
			return ""
		}
		return plainHTTP
	case *tls.CertificateVerificationError:
		return "" // what it holds says more
	}
	return plainHTTP
}

// alertWords names the alert the server ended the handshake with. crypto/tls
// keeps the alert's type unexported, so its text is looked up in Go's own table.
func alertWords(alert error) string {
	if alert == nil {
		return ""
	}
	text := textOf(alert)
	for n := range 256 {
		if text == tls.AlertError(n).Error() {
			return "The server ended the secure connection: " + strings.TrimPrefix(text, "tls: ") + "."
		}
	}
	return ""
}

var causeSentences = [...]string{
	CauseUnknown:  "The request failed, and the cause is not known.",
	CauseDNS:      "The server's name could not be looked up.",
	CauseRefused:  "Nothing answers at the server's address and port.",
	CauseReset:    "The connection ended before the answer was complete.",
	CauseTimeout:  "No answer came in time.",
	CauseTLS:      "The secure connection to the server failed.",
	CauseTooLarge: "The answer is larger than allowed.",
}

// Describe returns one fixed sentence for a person, CauseUnknown's for a value
// outside the constants. [Describe] says more of an error.
func (c Cause) Describe() string {
	if int(c) < len(causeSentences) {
		return causeSentences[c]
	}
	return causeSentences[CauseUnknown]
}

// Describe returns one fixed sentence for a person, without the code.
func (e *StatusError) Describe() string {
	code := 0
	if e != nil {
		code = e.Code
	}
	switch {
	case code == http.StatusUnauthorized:
		return "The server does not accept the key or the sign-in."
	case code == http.StatusForbidden:
		return "The server does not allow this."
	case code == http.StatusNotFound, code == http.StatusGone:
		return "The server does not have what was asked for."
	case code == http.StatusProxyAuthRequired: // of a proxy, for a call by plain HTTP
		return ProxyAuthRequired.Describe()
	case code == http.StatusTooManyRequests:
		return "The server asks for a pause, because too many requests came."
	case code == http.StatusBadGateway, code == http.StatusServiceUnavailable, code == http.StatusGatewayTimeout:
		return "The server is not available at the moment."
	case code >= 300 && code < 400 && code != http.StatusNotModified:
		return "The server points to another address."
	case code >= 400 && code < 500:
		return "The server refused the request."
	case code >= 500:
		return "The server reported a fault of its own."
	}
	return "The server gave an answer that was not expected."
}

var redirectSentences = [...]string{
	0:                   "The server points to another address, and this app does not follow it.",
	RedirectNotAllowed:  "The server points to another address, and this app follows none.",
	RedirectOtherOrigin: "The server points to another server, which is not allowed.",
	RedirectDowngrade:   "The server points from HTTPS to plain HTTP, which is not allowed.",
	RedirectTooMany:     "The server points from one address to the next too many times.",
	RedirectScheme:      "The server points to an address that is not a web address.",
}

// Describe returns one fixed sentence for a person.
func (r RedirectReason) Describe() string {
	if r > 0 && int(r) < len(redirectSentences) {
		return redirectSentences[r]
	}
	return redirectSentences[0]
}

// Describe returns the sentence of the error's Reason, without the target.
func (e *RedirectRefusedError) Describe() string {
	if e == nil {
		return redirectSentences[0]
	}
	return e.Reason.Describe()
}

var proxyConnectSentences = [...]string{
	0:                 "The connection through the proxy failed.",
	ProxyAuthRequired: "The proxy wants a login, or did not accept the one it got.",
	ProxyRefused:      "The proxy refused to connect to the server.",
	ProxyUnavailable:  "The proxy could not reach the server.",
	ProxyDialFailed:   "The proxy could not be reached.",
	ProxyLookupFailed: "The proxy's name could not be looked up.",
	ProxyTLSFailed:    "The secure connection to the proxy failed.",
}

// Describe returns one fixed sentence for a person.
func (r ProxyConnectReason) Describe() string {
	if r > 0 && int(r) < len(proxyConnectSentences) {
		return proxyConnectSentences[r]
	}
	return proxyConnectSentences[0]
}

// Describe returns the sentence of the error's reason. For [ProxyDialFailed] it
// also tells a proxy that kept silent and one that closed the connection.
func (e *ProxyConnectError) Describe() string {
	reason := e.ProxyConnectReason()
	if reason == ProxyDialFailed {
		switch {
		case e.Timeout():
			return "The proxy did not answer in time."
		case CauseOf(e) == CauseReset:
			return "The proxy closed the connection."
		}
	}
	return reason.Describe()
}
