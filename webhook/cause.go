package webhook

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	// maxErrorBody is more than a service's error takes; a longer one is cut and says
	// nothing.
	maxErrorBody = 64 << 10
	maxCause     = 240
	maxWord      = 64
)

// causeOf is what a refused answer says in codes: the service's own number or word for
// the error, and the fields it blames, such as "50035, embeds.0.title
// BASE_TYPE_MAX_LENGTH". The service's sentences stay out, since one can repeat the
// address or a key.
func causeOf(resp *http.Response, secrets []string) string {
	// An answer below 400 has no error in it, and the body of a 101 is the open
	// connection, which no context ends.
	if resp.StatusCode < http.StatusBadRequest {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if err != nil {
		return ""
	}
	c := causes{secrets: secrets}
	var answer map[string]any
	if json.Unmarshal(b, &answer) != nil {
		// Slack writes the word and nothing else, such as "invalid_payload".
		if s := strings.TrimSpace(string(b)); strings.Contains(s, "_") {
			return c.word(s)
		}
		return ""
	}
	for _, key := range []string{"code", "error_code", "errorCode", "id", "error"} {
		code := c.code(answer[key])
		if code != "" && code != strconv.Itoa(resp.StatusCode) && !strings.EqualFold(code, http.StatusText(resp.StatusCode)) {
			c.add(code)
			break
		}
	}
	for _, key := range slices.Sorted(maps.Keys(answer)) {
		if name := c.word(key); name != "" && answer[key] == "invalid" { // Pushover's form
			c.add(name + " invalid")
		}
	}
	c.blame(answer["errors"], nil)
	if c.more && c.text != "" {
		c.text += ", and more"
	}
	return c.text
}

// causes collects the codes of one answer.
type causes struct {
	text string
	// secrets are what secretParts gives.
	secrets []string
	more    bool // something did not fit
}

// secretParts are the pieces, in small letters, of every sealed value and of the path and
// query of the address that was asked. A piece of an address has six signs at least, since
// a short one, such as "hook", is a word of many codes, and one of a value has four.
func secretParts(t *Template, v Values, asked *url.URL) []string {
	path, _ := url.PathUnescape(asked.EscapedPath())
	query, _ := url.QueryUnescape(asked.RawQuery)
	parts := pieces(6, asked.EscapedPath(), path, asked.RawQuery, query)
	f := &filler{t: t, v: v}
	for _, x := range t.fields {
		if x.Kind.Sealed() && x.Kind != KindAddress {
			parts = append(parts, pieces(4, f.typed(x))...)
		}
	}
	return parts
}

// pieces are the runs of letters and digits in texts that have at least shortest signs.
func pieces(shortest int, texts ...string) []string {
	parts := strings.FieldsFunc(strings.ToLower(strings.Join(texts, " ")), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	return slices.DeleteFunc(parts, func(s string) bool { return len(s) < shortest })
}

// add puts s behind what is there while it fits, and nothing after the first that does
// not.
func (c *causes) add(s string) {
	c.more = c.more || len(c.text)+len(s) > maxCause
	if s == "" || c.more {
		return
	}
	if c.text != "" {
		c.text += ", "
	}
	c.text += s
}

// blame adds each field that Discord's tree of errors names, with its code. Every step
// of the tree is a field's name or its place in a list.
func (c *causes) blame(tree any, path []string) {
	fields, _ := tree.(map[string]any)
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		list, ok := fields[key].([]any)
		if key != "_errors" || !ok || len(list) == 0 {
			step := c.word(key)
			if step == "" {
				step = "?"
			}
			c.blame(fields[key], append(slices.Clip(path), step))
			continue
		}
		first, _ := list[0].(map[string]any)
		c.add(strings.TrimSpace(strings.Join(path, ".") + " " + c.code(first["code"])))
	}
}

// code is a number of up to seven digits or a word, "" for anything else.
func (c *causes) code(v any) string {
	switch v := v.(type) {
	case float64:
		if n := int(v); v > 0 && v < 1e7 && float64(n) == v && !c.secret(strconv.Itoa(n)) {
			return strconv.Itoa(n)
		}
	case string:
		return c.word(v)
	}
	return ""
}

// wordShape is a name in a program. Three digits in a row end it: a key or an ID has them.
var wordShape = regexp.MustCompile(`^(\d{0,2}[A-Za-z_.-])*\d{0,2}$`)

// word is s when it has that shape and nothing of a secret, else "".
func (c *causes) word(s string) string {
	if len(s) > maxWord || !wordShape.MatchString(s) {
		return ""
	}
	if c.secret(s) {
		return ""
	}
	return s
}

// secret reports that s holds a part of a secret, or is a piece of one.
func (c *causes) secret(s string) bool {
	s = strings.ToLower(s)
	return slices.ContainsFunc(c.secrets, func(part string) bool {
		return strings.Contains(s, part) || len(s) > 3 && strings.Contains(part, s)
	})
}
