package httpclient

import "net/http"

// NewStatusErrorForURL builds the *StatusError GetBytes returns for rawURL, so
// the external tests can pin how Error() renders a URL.
func NewStatusErrorForURL(rawURL string, code int) *StatusError {
	return newStatusError(&http.Response{StatusCode: code, Header: http.Header{}}, rawURL)
}
