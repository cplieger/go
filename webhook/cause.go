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
	// maxErrorBody is more than a service's error takes; a longer one is cut and says
	// nothing.
	maxErrorBody = 4 << 10
	maxCause     = 240
	maxWord      = 64
)

// causeOf is what a refused answer says in codes: the service's own number or word for
// the error, and the fields it blames, such as "50035, embeds.0.title
// BASE_TYPE_MAX_LENGTH". The service's sentences stay out, since one can repeat the
// address or a key.
func causeOf(resp *http.Response, v Values) string {
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if err != nil {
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
			c.add(code)
			break
		}
	}
	c.blame(answer["errors"], nil)
	if c.more && c.text != "" {
		c.text += ", and more"
	}
	return c.text
}

// causes collects the codes of one answer to a message sent with v.
type causes struct {
	v    Values
	text string
	more bool // something did not fit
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
