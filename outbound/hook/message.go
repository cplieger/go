package hook

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/core/textsafe"
)

// Message is what is said. Each part has a name in the Body of a [Way]:
// {title}, {text}, {app}, {level}, {priority}, {link}, {time}, {kind}, {state}
// and {values}.
type Message struct {
	Title string // one short line
	Text  string // the sentence; put what somebody else wrote through Plain first
	App   string
	Level string // such as urgent
	Link  string // the whole address of the place it is about
	Kind  string // for a program: what sort of message it is
	State string // for a program: raised, or over
	Time  time.Time
	// 1 to 5, the highest most urgent, as ntfy counts; 0 is 3.
	Priority int
	// For a program: what the sentence was made of.
	Values map[string]any
}

const (
	keyName   = "{key}"
	titleMost = 200
	textMost  = 1000 // Pushover takes 1024 characters, Discord 2000
)

// name is a name in braces.
var name = regexp.MustCompile(`\{[a-z_]+\}`)

// part is what stands for a name: a text, and what it is alone between two
// quotation marks when that is no text.
type part struct {
	text  string
	alone jsontext.Value
}

func (w *Way) names(m *Message) map[string]part {
	at := ""
	if !m.Time.IsZero() {
		at = m.Time.UTC().Format(time.RFC3339)
	}
	values, err := json.Marshal(m.Values, json.Deterministic(true))
	if err != nil || m.Values == nil {
		values = []byte("{}")
	}
	priority := strconv.Itoa(3)
	if m.Priority != 0 {
		priority = strconv.Itoa(min(max(m.Priority, 1), 5))
	}
	line := func(s string) part { return part{text: textsafe.Line(s, titleMost)} }
	return map[string]part{
		keyName: {text: w.Key.Reveal()}, "{title}": line(m.Title), "{text}": {text: textsafe.Text(m.Text, textMost)},
		"{app}": line(m.App), "{level}": line(m.Level), "{kind}": line(m.Kind), "{state}": line(m.State),
		"{link}": {text: textsafe.Line(m.Link, 2000)}, "{time}": {text: at},
		"{priority}": {priority, jsontext.Value(priority)}, "{values}": {string(values), values},
	}
}

// fill puts the parts into the texts of body and writes it anew, so that no
// part can break the JSON around it. What a part says is never looked at for
// names again.
func fill(body string, parts map[string]part) ([]byte, error) {
	d := jsontext.NewDecoder(strings.NewReader(body))
	var out bytes.Buffer
	e := jsontext.NewEncoder(&out)
	for begun := false; ; begun = true {
		whole := begun && d.StackDepth() == 0
		kind, n := d.StackIndex(d.StackDepth())
		isName := kind == '{' && n%2 == 0
		t, err := d.ReadToken()
		if errors.Is(err, io.EOF) && whole {
			return bytes.TrimSpace(out.Bytes()), nil
		}
		if err != nil || whole {
			return nil, &FieldError{inBody, malformed, "it is no JSON"}
		}
		if t.Kind() != '"' || isName {
			err = e.WriteToken(t)
		} else {
			err = write(e, t.String(), parts)
		}
		if err != nil {
			return nil, err
		}
	}
}

func write(e *jsontext.Encoder, text string, parts map[string]part) error {
	if p, ok := parts[text]; ok && p.alone != nil {
		return e.WriteValue(p.alone)
	}
	for _, n := range name.FindAllString(text, -1) {
		if _, ok := parts[n]; !ok {
			return &FieldError{inBody, "unknown_name", "it holds a name that stands for nothing; there are " + Names()}
		}
	}
	return e.WriteToken(jsontext.String(name.ReplaceAllStringFunc(text, func(n string) string { return parts[n].text })))
}

// Names lists what can stand in the Body of a Way.
func Names() string {
	return strings.Join(slices.Sorted(maps.Keys((&Way{}).names(&Message{}))), " ")
}

// tame breaks what a chat takes for a command: a call to everybody, a mention,
// a link that hides where it leads. The word joiner shows nothing.
var tame = strings.NewReplacer("@", "@\u2060", "<", "\u2039", ">", "\u203a", "](", "]\u2060(")

// Plain takes the power from a text somebody else wrote, such as the title of
// a file, before it goes into a sentence: no chat takes it for more than text.
func Plain(s string) string { return tame.Replace(s) }
