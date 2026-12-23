package httpclient

import (
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/cplieger/go/proxyrule"
)

// ConnectAnswerTimeout is the bound a built transport puts on a CONNECT
// answer.
func ConnectAnswerTimeout() time.Duration { return time.Duration(connectAnswerTimeout.Load()) }

// SetConnectAnswerTimeout sets that bound for a test that is not parallel and
// restores it at the test's end.
func SetConnectAnswerTimeout(t interface{ Cleanup(func()) }, d time.Duration) {
	old := connectAnswerTimeout.Swap(int64(d))
	t.Cleanup(func() { connectAnswerTimeout.Store(old) })
}

// SettingReason is the reason ProxyFunc's refusal carries for err, an error
// from proxyrule.ParseURL, so a test can feed it errors ParseURL does not
// return today.
func SettingReason(err error) proxyrule.Reason { return settingReason(err) }

// NewStatusErrorForURL builds the *StatusError GetBytes returns for rawURL, so
// the external tests can pin how Error() renders a URL.
func NewStatusErrorForURL(rawURL string, code int) *StatusError {
	return newStatusError(&http.Response{StatusCode: code, Header: http.Header{}}, rawURL)
}

// SOCKSTextKnown reports whether err holds a "socks connect" *net.OpError
// whose cause text socksReasons maps, so a test fails when a Go release
// changes a text whose reason equals the unknown-text default.
func SOCKSTextKnown(err error) bool {
	op, ok := errors.AsType[*net.OpError](err)
	if !ok || op.Op != "socks connect" || op.Err == nil {
		return false
	}
	cause := op.Err
	if d, reduced := cause.(*diagError); reduced {
		cause = unbox(d.own)
	}
	_, ok = socksReasons[socksText(cause)]
	return ok
}
