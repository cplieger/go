package webhook

import (
	"strings"
	"time"
	"unicode"
)

// Level is how much a message matters. The zero value is Info.
type Level uint8

// The levels, the quietest first.
const (
	Info Level = iota
	Important
	Critical
)

// levelOver is the key a template's levels use for a message that is over.
const levelOver = "over"

// levelKeys are the keys each entry of a template's levels has.
var levelKeys = [...]string{Info.String(), Important.String(), Critical.String(), levelOver}

// String returns "info", "important" or "critical".
func (l Level) String() string {
	switch l {
	case Critical:
		return "critical"
	case Important:
		return "important"
	default:
		return "info"
	}
}

// Detail is one fact beside a message's text.
type Detail struct {
	Name, Value string
}

// Message is what is sent. Title and Text are plain text: the template's markup
// takes the force out of signs the service would read. Everything in it leaves
// the house, so it holds only what the receiver may read.
type Message struct {
	// Time is when it happened; the zero value leaves it out.
	Time time.Time
	// Title and Text are the words. An empty Text is sent as the title.
	Title, Text string
	// App names the sender, Kind the kind of message in the app's own words.
	App, Kind string
	// ID is the same for each try of one message, so a receiver can tell a repeat.
	ID string
	// Link is a whole address, or empty.
	Link    string
	Details []Detail
	Level   Level
	// Over marks the message that says a problem has ended: a template may give it
	// another colour. The words have to say it too, since most services show none.
	Over bool
}

// origin says how a name's value is treated where a service reads signs.
type origin uint8

const (
	ours    origin = iota // the package's own words: never touched
	address               // a link: only what would end it
	foreign               // words that may hold what a stranger typed
)

// nameLink is the one name of a message whose value is never cut.
const nameLink = "link"

// words are the names whose values may be shortened to fit a limit.
var words = []string{"title", "text", "app", "details"}

// messageNames are the names a template or a person may write in braces.
var messageNames = map[string]func(*Message) (string, origin){
	"title": func(m *Message) (string, origin) { return line(m.Title), foreign },
	"text": func(m *Message) (string, origin) {
		if strings.TrimSpace(m.Text) == "" {
			return line(m.Title), foreign
		}
		return lines(m.Text), foreign
	},
	"app":    func(m *Message) (string, origin) { return line(m.App), foreign },
	"kind":   func(m *Message) (string, origin) { return line(m.Kind), ours },
	"id":     func(m *Message) (string, origin) { return line(m.ID), ours },
	nameLink: func(m *Message) (string, origin) { return line(m.Link), address },
	"level": func(m *Message) (string, origin) {
		return m.Level.String(), ours
	},
	"state": func(m *Message) (string, origin) {
		if m.Over {
			return levelOver, ours
		}
		return "new", ours
	},
	"time": func(m *Message) (string, origin) {
		if m.Time.IsZero() {
			return "", ours
		}
		return m.Time.UTC().Format(time.RFC3339), ours
	},
	"details": func(m *Message) (string, origin) {
		out := make([]string, 0, len(m.Details))
		for _, d := range m.Details {
			out = append(out, line(d.Name)+": "+line(d.Value))
		}
		return strings.Join(out, "\n"), foreign
	},
}

// line makes s one line without control characters.
func line(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

// lines is line for a text of several lines.
func lines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	parts := strings.Split(s, "\n")
	for i, p := range parts {
		parts[i] = line(p)
	}
	return strings.Join(parts, "\n")
}
