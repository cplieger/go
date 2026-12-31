package ssrf

import (
	"errors"
	"net"
)

var kindSentences = [...]string{
	0:                    "The address is not allowed.",
	KindInvalidURL:       "The address is not a valid web address.",
	KindBadScheme:        "The address uses a protocol that is not allowed.",
	KindEmptyHost:        "The address names no server.",
	KindLocalhost:        "The address leads to this machine, which is not allowed.",
	KindBareHostname:     "The server's name has no dot, which is not allowed.",
	KindNonPublicIP:      "The address is not public, and only public ones are allowed.",
	KindDNSFailed:        "The server's name could not be looked up.",
	KindPolicyDenied:     "The address leads to a place that is not allowed.",
	KindBadPort:          "The address uses a port that is not allowed.",
	KindTooManyRedirects: "The server points from one address to the next too many times.",
	KindInvalidHost:      "The server's name is not a valid name.",
	KindProtocolsRefused: "The connection is set up in a way that is not safe.",
}

// Describe returns one fixed sentence for a person.
func (k ErrorKind) Describe() string {
	if k > 0 && int(k) < len(kindSentences) {
		return kindSentences[k]
	}
	return kindSentences[0]
}

// Describe says in one fixed sentence for a person why the request was refused.
// It holds neither the host nor the refused value. For [KindDNSFailed] it tells
// a wrong name from a name server that is away. httpclient's Describe finds it.
func (e *Error) Describe() string {
	if e == nil {
		return kindSentences[0]
	}
	if e.Kind == KindDNSFailed {
		// The sentences httpclient has for the same three.
		switch d, ok := errors.AsType[*net.DNSError](e); {
		case !ok || d == nil:
		case d.IsTimeout:
			return "The name server did not answer in time."
		case d.IsNotFound:
			return "The server's name leads to no address."
		case d.IsTemporary:
			return "The name server could not look up the server's name."
		}
	}
	return e.Kind.Describe()
}

var proxySentences = [...]string{
	0:                     "The connection through the proxy failed.",
	ProxyFuncFailed:       "The app could not work out which proxy to use.",
	ProxyInvalidURL:       "The proxy's address is not valid.",
	ProxySchemeRefused:    "This kind of proxy cannot be used here.",
	ProxyLookupFailed:     "The proxy's name could not be looked up.",
	ProxyDialFailed:       "The proxy could not be reached.",
	ProxyTLSFailed:        "The secure connection to the proxy failed.",
	ProxyTimeout:          "The proxy did not answer in time.",
	ProxyAuthRequired:     "The proxy wants a login, or did not accept the one it got.",
	ProxyRefused:          "The proxy refused to connect to the server.",
	ProxyClosed:           "The proxy closed the connection.",
	ProxyBadResponse:      "The proxy's answer could not be read.",
	ProxyFixedHostInvalid: "A name that the proxy is to look up is not valid.",
	ProxyUnavailable:      "The proxy could not reach the server.",
}

// Describe returns one fixed sentence for a person.
func (r ProxyReason) Describe() string {
	if r > 0 && int(r) < len(proxySentences) {
		return proxySentences[r]
	}
	return proxySentences[0]
}

// Describe returns the sentence of the error's Reason, without the proxy's
// address.
func (e *ProxyError) Describe() string {
	if e == nil {
		return proxySentences[0]
	}
	return e.Reason.Describe()
}

// CauseWord is the short word for a log line, such as "non_public_ip", which
// httpclient.CauseWord finds. It is "" for [KindDNSFailed], whose cause has the word that
// every other failed lookup has.
func (e *Error) CauseWord() string {
	if e == nil || e.Kind == KindDNSFailed {
		return ""
	}
	return e.Kind.String()
}

// CauseWord is the short word for a log line, such as "proxy_refused", which
// httpclient.CauseWord finds.
func (e *ProxyError) CauseWord() string {
	if e == nil {
		return ""
	}
	return "proxy_" + e.Reason.String()
}
