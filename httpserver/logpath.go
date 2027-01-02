package httpserver

import (
	"net/http"
	"net/url"
	"path"
	"strings"
)

// maxPathValue is the longest value of a path that is asked about, also for all the rest of one.
const maxPathValue = 128

// WithPathValue lets a part of a route stand in the log. The path of a request that a route
// answers is recorded as the route with its values, and a value counts as a possible key: so
// `/hooks/{key}` stays as it is written there. For a part that is named here known alone
// decides, as in WithPathValue("beat", beats.Known) for `/api/beats/{beat}/ping`. In any other
// part a number of up to 19 digits stands in the log. known gets the decoded
// value of a part called name in any route, all the rest for a {name...}, once for each line. A
// value of more than 128 bytes is not asked about and reads as the part. known runs while the line is written, so it asks memory and no disk. The last call for a name
// wins, and a nil known is ignored.
//
// A route that ends in a slash or in {name...} takes all the rest. Where no option names it, that
// is recorded as the mux read it, without double slashes and dot segments where the route has a {part}.
// The whole path is recorded as it was sent where Logging sees no route: for an address that
// none answers, a method that does not fit, a request that was refused before the mux, and
// behind a middleware that hands on a copy of the request without its Pattern.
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

// askedPath is the path of a request as it arrived. A handler may change the request's own.
type askedPath struct{ plain, escaped string }

// routeOf is the pattern that answers r, "" for none. For a CONNECT that the mux sends on to
// the same address with a slash at its end, it gives that address as the pattern.
func routeOf(r *http.Request) string {
	if r.Method == http.MethodConnect && r.Pattern == r.URL.Path+"/" {
		return ""
	}
	return r.Pattern
}

// routePath is the path that is recorded where the app has no policy of its own. The values
// are read from the address and not with PathValue, which a request that was copied on the
// way to the mux does not have.
func (c *logConfig) routePath(r *http.Request, asked askedPath) string {
	pattern := routeOf(r)
	i := strings.IndexByte(pattern, '/')
	if i < 0 || !strings.Contains(pattern[i:], "{") {
		return asked.plain
	}
	parts := strings.Split(pattern[i+1:], "/")
	sent := strings.SplitN(cleaned(asked.escaped)[1:], "/", len(parts)) // the last one is all the rest
	var b strings.Builder
	for n, part := range parts {
		b.WriteByte('/')
		value, there := "", n < len(sent)
		if there {
			value = unescaped(sent[n])
		}
		switch {
		case part == "{$}":
		case part == "", strings.HasSuffix(part, "...}"):
			if name := strings.Trim(part, "{.}"); c.pathValues[name] != nil && value != "" && !c.shown(name, value) {
				value = part
			}
			b.WriteString(value)
			return b.String()
		case part[0] != '{':
			if there && value != part { // somebody changed the address before the mux: say no more than the route
				return pattern[i:]
			}
			b.WriteString(part)
		case c.shown(part[1:len(part)-1], value):
			b.WriteString(value)
		default:
			b.WriteString(part)
		}
	}
	return b.String()
}

// cleaned is p as the mux looks at it: without a double slash or a dot segment, and with the
// slash at its end.
func cleaned(p string) string {
	c := path.Clean("/" + p)
	if strings.HasSuffix(p, "/") && c != "/" {
		c += "/"
	}
	return c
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
	if known := c.pathValues[name]; known != nil {
		return known(value) // also for a number: a key can be made of digits alone
	}
	return len(value) <= 19 && strings.Trim(value, "0123456789") == ""
}
