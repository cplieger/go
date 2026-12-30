package httpwiretest

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/cplieger/go/httpwire"
)

// WithSecrets proves that no refusal, kept answer or log line shows a secret:
// one of the made-up texts that the test put into its requests and its store.
// logs answers all that the app has logged so far, such as a buffer's String.
// A Keyed row's case is served twice, which reads its kept answer. A secret
// is at least eight letters, digits, "-" or "_", which every encoding leaves
// as they are. docs/testing.md says which successes it reads.
func WithSecrets(logs func() string, secrets ...string) Option {
	return func(o *options) { o.logs, o.secrets = logs, slices.Clone(secrets) }
}

// plainSecrets fails t for a WithSecrets that could find nothing.
func (c *checker) plainSecrets() bool {
	c.t.Helper()
	if c.logs == nil && c.secrets == nil {
		return true
	}
	if c.logs == nil || len(c.secrets) == 0 {
		c.t.Fatal("httpwiretest: WithSecrets needs the app's log and one secret at least")
		return false
	}
	for _, s := range c.secrets {
		if len(s) < 8 || strings.ContainsFunc(s, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
		}) {
			c.t.Fatalf("httpwiretest: WithSecrets: %q is not eight or more letters, digits, \"-\" or \"_\", so an answer could hold it in another spelling", s)
			return false
		}
	}
	return true
}

func (c *checker) logged() int {
	if c.logs == nil {
		return 0
	}
	return len(c.logs())
}

// keepsSecrets fails an answer, and the log since it held before bytes, for
// each secret in it.
func (c *checker) keepsSecrets(ep *httpwire.Endpoint, a answer, before int) {
	if len(c.secrets) == 0 {
		return
	}
	header, body := a.sent().Clone(), a.rec.Body.String()
	if a.rec.Code < http.StatusBadRequest {
		header.Del("Set-Cookie") // where a sign-in belongs
		if ep.ShownOnce || ep.Kind == httpwire.Raw {
			body = ""
		}
	}
	lines := c.logs()
	lines = lines[min(before, len(lines)):]
	for _, s := range c.secrets {
		if strings.Contains(body, s) {
			a.fail("the body shows the secret %q: %s", s, clip([]byte(body)))
		}
		if strings.Contains(fmt.Sprint(header), s) {
			a.fail("a header shows the secret %q", s)
		}
		for line := range strings.Lines(lines) {
			if strings.Contains(line, s) {
				a.fail("the app logged the secret %q: %s", s, clip([]byte(line)))
				break
			}
		}
	}
}

// refusedFirst fails a Refused case that was not refused before the handler.
func (c *checker) refusedFirst(ep *httpwire.Endpoint, r *http.Request, got served) {
	at := fmt.Sprintf("httpwiretest: row %q, %s %s answered %d %s, and the case is Refused: ", ep.Name, r.Method, r.URL.RequestURI(), got.Code, answerCode(got.ResponseRecorder))
	switch {
	case got.ran:
		c.t.Error(at + "the row's handler ran, so refuse the request before it, in the guard or in the row's types")
	case got.Code < http.StatusBadRequest:
		c.t.Error(at + "want a refusal")
	case got.Code == http.StatusInternalServerError:
		c.t.Error(at + "the server failed, so the test does not show what refuses the request")
	}
}
