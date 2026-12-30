package webhook

import (
	"cmp"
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
		return c.word(strings.TrimSpace(string(b)))
	}
	for _, key := range []string{"code", "error_code", "errorCode", "id", "error"} {
		code := c.code(answer[key])
		if code != "" && code != strconv.Itoa(resp.StatusCode) {
			c.add(code)
			break
		}
	}
	for _, key := range slices.Sorted(maps.Keys(answer)) {
		if name := c.step(key); name != "" && answer[key] == "invalid" { // Pushover's form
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

// secretParts are, in small letters, the pieces of every sealed value and of the address
// that was asked: of its path, and of its query without the names there. A piece of an
// address has six signs at least, since a short one, such as "hook", is a word of many
// codes, and one of a value has four. Whole, a step of the path, a value of the query and
// a word of a sealed value count from four signs on, such as "my_door_bell".
func secretParts(t *Template, v Values, asked *url.URL) []string {
	steps := strings.Split(asked.EscapedPath(), "/")
	for pair := range strings.FieldsFuncSeq(asked.RawQuery, func(r rune) bool { return r == '&' || r == ';' }) {
		name, value, named := strings.Cut(pair, "=")
		if !named {
			value = name
		}
		steps = append(steps, value)
	}
	for _, step := range steps {
		if read, err := url.QueryUnescape(step); err == nil {
			steps = append(steps, read, strings.ReplaceAll(read, " ", "+")) // a '+' of the path is one
		}
	}
	parts := pieces(6, steps...)
	for _, step := range steps {
		if step = strings.ToLower(step); len(step) > 3 && !shortWord.MatchString(step) {
			parts = append(parts, step)
		}
	}
	f := &filler{t: t, v: v}
	for _, x := range t.fields {
		if x.Kind.Sealed() && x.Kind != KindAddress {
			parts = append(parts, pieces(4, f.typed(x))...)
			parts = append(parts, slices.DeleteFunc(strings.Fields(strings.ToLower(f.typed(x))), func(s string) bool { return len(s) < 4 })...)
		}
	}
	return parts
}

// shortWord is a step of one short word, which stands in many codes.
var shortWord = regexp.MustCompile(`^[a-z]{1,5}$`)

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
			c.blame(fields[key], append(slices.Clip(path), cmp.Or(c.step(key), "?")))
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

// wordShape is an error's name, such as "invalid_payload", "BASE_TYPE_MAX_LENGTH" or
// "web.incoming_webhook.text.app_error": words of small letters or of capitals, with
// something between them. A key that a program made has digits in it, or both.
var wordShape = regexp.MustCompile(`^([a-z]{1,24}([_.][a-z]{1,24}){1,7}|[A-Z]{1,24}([_.][A-Z]{1,24}){1,7})$`)

func (c *causes) word(s string) string {
	if !wordShape.MatchString(s) || c.secret(s) {
		return ""
	}
	return s
}

// stepShape is a field's name, or a place in a list.
var stepShape = regexp.MustCompile(`^([a-z_]{1,32}|\d{1,2})$`)

func (c *causes) step(s string) string {
	if !stepShape.MatchString(s) || c.secret(s) {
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
