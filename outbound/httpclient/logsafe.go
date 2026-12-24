package httpclient

import (
	"errors"
	"io/fs"
	"net/textproto"
	"net/url"
)

// LogSafeError returns err with a text that is safe in a log: this package's own
// words for what is known about it. The address, its path and query with it, and
// whatever a server or another package wrote are never in the text, and an error
// nothing is known about reads "transport failure". A wrapper's own words are
// lost too, so reduce first and wrap then.
//
// errors.Is, errors.As, [IsTransient] and [CauseOf] answer as on err, with one
// exception: errors.As gives no *url.Error, which holds the address. What it does
// give is the original: do not log that. It returns nil for nil.
func LogSafeError(err error) error {
	switch err.(type) {
	case nil, *safeError, *StatusError, *ResponseTooLargeError, *RedirectRefusedError, *settingError, *exhaustedError:
		return err
	}
	if tree(err) == nil {
		return &safeError{text: unknownFailure} // it has no end, so nothing may look into it
	}
	if proxy, ok := ProxyConnectErrorOf(err); ok && !has[*ProxyConnectError](err) {
		err = errors.Join(proxy, err) // so that errors.As finds it
	}
	return &safeError{err: err, text: safeText(err)}
}

const unknownFailure = "transport failure"

func safeText(err error) string {
	for _, e := range tree(err) {
		switch e.(type) {
		case *safeError, *StatusError, *RedirectRefusedError, *ProxyConnectError, *settingError, *exhaustedError, *stageError,
			interface{ LogSafe() }: // such as *site.Error
			return e.Error()
		}
	}
	if _, words := diagnose(err); words != "" {
		return words
	}
	ue, ok := errors.AsType[*url.Error](err)
	switch {
	case ok && ue.Op == "parse":
		return "bad request url"
	case has[*fs.PathError](err):
		return "file operation failed"
	case has[textproto.ProtocolError](err):
		return "malformed response header"
	}
	return unknownFailure
}

// safeError hides err behind a text. It has no Unwrap, so code that prints an
// error piece by piece does not print err.
type safeError struct {
	err  error
	text string
}

func (e *safeError) Error() string { return e.text }

// GoString keeps %#v from printing err.
func (e *safeError) GoString() string { return e.text }

func (e *safeError) Is(target error) bool { return errors.Is(e.err, target) }

func (e *safeError) As(target any) bool {
	if _, address := target.(**url.Error); address {
		return false
	}
	return errors.As(e.err, target)
}

// Timeout and Temporary make it a net.Error, so that errors.As for one stops
// here and not at the *url.Error, and http.Client reads a timeout from it.
func (e *safeError) Timeout() bool   { return isTimeout(e.err) }
func (e *safeError) Temporary() bool { return false }
