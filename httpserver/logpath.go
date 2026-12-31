package httpserver

import (
	"net/http"
	"net/url"
	"path"
	"strings"
)

// maxPathValue is the longest value of a path that is asked about. A known one is a short
// name or an id.
const maxPathValue = 128

// WithPathValue lets a part of a route stand in the log. The path of a request that a route
// answers is recorded as the route with its values, and a value counts as a possible key: so
// `/hooks/{key}` stays as it is written there. A number of up to 19 digits stands in the log
// by itself, and so does every value for which known says yes, as in
// WithPathValue("beat", beats.Known) for `/api/beats/{beat}/ping`. known gets the decoded
// value of a part called name in any route, one of at most 128 bytes, once for each line. It
// runs while the line is written, so it asks memory and no disk. The last call for a name
// wins, and a nil known is ignored.
//
// A route that ends in a slash or in {name...} takes what it does not name. That is recorded
// as it was sent, and so is the whole path of a request that no route answers.
func WithPathValue(name string, known func(value string) bool) LogOption {
	return func(c *logConfig) {
		if known == nil {
			return
		}
		if c.pathValues == nil {
			c.pathValues = map[string]func(string) bool{}
		}
		c.pathValues[name] = known
	}
}

// routePath is the path that is recorded where the app has no policy of its own, whole for the
// path as it came. The values
// are read from the address and not with PathValue, which a request that was copied on the
// way to the mux does not have.
func (c *logConfig) routePath(r *http.Request, whole string) string {
	i := strings.IndexByte(r.Pattern, '/')
	if i < 0 || !strings.Contains(r.Pattern[i:], "{") {
		return whole
	}
	sent := strings.Split(path.Clean("/" + r.URL.EscapedPath())[1:], "/") // as the mux cleans it
	var b strings.Builder
	for n, part := range strings.Split(r.Pattern[i+1:], "/") {
		b.WriteByte('/')
		switch {
		case part == "{$}":
		case part == "", strings.HasSuffix(part, "...}"):
			if n < len(sent) {
				b.WriteString(unescaped(strings.Join(sent[n:], "/")))
			}
			return b.String()
		case part[0] == '{' && n < len(sent):
			value := unescaped(sent[n])
			if !c.shown(part[1:len(part)-1], value) {
				value = part
			}
			b.WriteString(value)
		default:
			b.WriteString(part)
		}
	}
	return b.String()
}

func unescaped(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

func (c *logConfig) shown(name, value string) bool {
	if value == "" || len(value) > maxPathValue {
		return false
	}
	if len(value) <= 19 && strings.Trim(value, "0123456789") == "" {
		return true
	}
	known := c.pathValues[name]
	return known != nil && known(value)
}
