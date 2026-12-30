package webhook

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	// maxErrorBody is more than a service's error takes; a longer answer says nothing.
	maxErrorBody = 4 << 10
	maxCause     = 240
	maxBlamed    = 4
	maxBlameDeep = 8
	maxWord      = 64
)

// causeOf is what a refused answer says in codes: the service's own number or word for
// the error, and the fields it blames, such as "50035, embeds.0.title
// BASE_TYPE_MAX_LENGTH". The service's sentences stay out, since one can repeat the
// address or a key.
func causeOf(resp *http.Response, v Values) string {
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody+1))
	if err != nil || len(b) > maxErrorBody {
		return ""
	}
	c := causes{v: v}
	var answer map[string]any
	if json.Unmarshal(b, &answer) != nil {
		// Slack writes the word and nothing else, such as "invalid_payload".
		if s := strings.TrimSpace(string(b)); strings.Contains(s, "_") {
			return c.word(s)
		}
		return ""
	}
	for _, key := range []string{"code", "error_code", "errorCode", "id", "error"} {
		if code := c.code(answer[key]); code != "" && code != strconv.Itoa(resp.StatusCode) {
			c.parts = append(c.parts, code)
			break
		}
	}
	c.blame(answer["errors"], nil)
	return c.String()
}

// causes collects the codes of one answer to a message sent with v.
type causes struct {
	v     Values
	parts []string
}

// String joins the parts that fit, and says when some do not.
func (c *causes) String() string {
	s := strings.Join(c.parts, ", ")
	for more := len(c.parts); len(s) > maxCause; {
		more--
		s = strings.Join(c.parts[:more], ", ") + ", and more"
	}
	return s
}

// blame adds each field that Discord's tree of errors names, with its code. Every step
// of the tree is a field's name or its place in a list.
func (c *causes) blame(tree any, path []string) {
	fields, _ := tree.(map[string]any)
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		if len(c.parts) > maxBlamed || len(path) == maxBlameDeep {
			return
		}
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
		if s := strings.TrimSpace(strings.Join(path, ".") + " " + c.code(first["code"])); s != "" {
			c.parts = append(c.parts, s)
		}
	}
}

// code is a number of up to seven digits or a word, "" for anything else.
func (c *causes) code(v any) string {
	switch v := v.(type) {
	case float64:
		if n := int(v); v > 0 && v < 1e7 && float64(n) == v {
			return strconv.Itoa(n)
		}
	case string:
		return c.word(v)
	}
	return ""
}

// wordShape is a name in a program. Three digits in a row end it: a key or an ID has them.
var wordShape = regexp.MustCompile(`^(\d{0,2}[A-Za-z_.-])*\d{0,2}$`)

// word is s when it has that shape and is neither a part of a value nor holds one,
// else "".
func (c *causes) word(s string) string {
	if len(s) > maxWord || !wordShape.MatchString(s) {
		return ""
	}
	low := strings.ToLower(s)
	for _, secret := range c.v {
		typed := strings.ToLower(secret.Reveal())
		if len(typed) > 3 && strings.Contains(low, typed) || len(low) > 3 && strings.Contains(typed, low) {
			return ""
		}
	}
	return s
}
