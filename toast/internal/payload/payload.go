// Package payload builds a push's JSON in its host's envelope and cuts it
// to webpush.MaxPayload: the oldest closes entry first, then data.cp.words,
// then the outer words for their last-cut form. It never truncates: a
// payload still over after every cut is an error.
package payload

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/cplieger/go/webpush"
)

// MaxCloses is how many closes entries a payload carries at most.
const MaxCloses = 20

// ErrOversize reports a payload over webpush.MaxPayload after every cut, a
// bound toast failed to keep.
var ErrOversize = errors.New("payload: over the push limit after every cut")

// The levels as data.cp.level names them.
const (
	Critical  = "critical"
	Important = "important"
	Info      = "info"
)

// Text is a title and a body.
type Text struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// Forms are the late summary's words, with {n} and {title} slots.
type Forms struct {
	TitleOne   string `json:"title_one"`
	TitleOther string `json:"title_other"`
	BodyOne    string `json:"body_one"`
	BodyOther  string `json:"body_other"`
}

// Late is the worker's late policy: a push more than AfterMS after its
// timestamp is late, and Mode says whether it folds or shows on its own.
type Late struct {
	Mode    string `json:"mode"`
	AfterMS int64  `json:"after_ms"`
}

// LatePolicy answers a level's late policy: fresh for 1 h, 15 min or
// 5 min by level, and shown on its own for a LockedBoth kind.
func LatePolicy(level string, locked bool) Late {
	after := 5 * time.Minute
	switch level {
	case Critical:
		after = time.Hour
	case Important:
		after = 15 * time.Minute
	}
	mode := "fold"
	if locked {
		mode = "own"
	}
	return Late{AfterMS: after.Milliseconds(), Mode: mode}
}

// Close is one closed toast the device closes at or below Rev.
type Close struct {
	ID  string
	Rev uint64
}

// Input is everything one push carries.
type Input struct {
	Raised time.Time // the toast's raised_at, the notification's timestamp
	Late   Late
	// Outer is what a platform shows with no worker check; Named is the
	// kind's words for the worker, left out when it equals Outer; Last is
	// the outer words the last cut sends: the nameless variant or Fallback.
	Outer, Named, Last Text
	Fallback           Text
	Forms              Forms
	Origin             string // the subscription's origin, for navigate
	Lang               string
	Tag                string // the subject
	ID                 string
	Binding            string
	Kind               string
	Level              string
	Action             string
	Closes             []Close // newest first; past MaxCloses are left out
	Rev                uint64
	Badge              int
	Declarative        bool // Apple's host: the declarative envelope
	RequireInteraction bool
	Silent             bool // a replacement
	Locked             bool // a LockedBoth kind
	Private            bool // the subscription hides names
}

// Payload is a built push body and the cuts it took.
type Payload struct {
	JSON    []byte
	Closes  int  // the closes entries it carries, the newest
	Named   bool // it carries data.cp.words
	Swapped bool // its outer words are Input.Last
}

// Build encodes in for its envelope and cuts it to webpush.MaxPayload, in
// order: the oldest closes entry while over; with none left, data.cp.words
// out and every entry back; then Last as the outer words, every entry
// back. It answers ErrOversize when the last cut is still over.
func Build(in *Input) (Payload, error) {
	type cut struct {
		outer   Text
		named   bool
		swapped bool
	}
	named := in.Named != in.Outer
	cuts := []cut{{outer: in.Outer, named: named}}
	if named {
		cuts = append(cuts, cut{outer: in.Outer})
	}
	if in.Last != in.Outer {
		cuts = append(cuts, cut{outer: in.Last, swapped: true})
	}
	for _, c := range cuts {
		for k := min(len(in.Closes), MaxCloses); k >= 0; k-- {
			b, err := encode(in, c.outer, c.named, k)
			if err != nil {
				return Payload{}, err
			}
			if len(b) <= webpush.MaxPayload {
				return Payload{JSON: b, Closes: k, Named: c.named, Swapped: c.swapped}, nil
			}
		}
	}
	return Payload{}, ErrOversize
}

// declarative is web_push's value in a declarative push message (W3C Push
// API, "declarative push message").
const declarative = 8030

type envelope struct {
	Notification notification `json:"notification"`
	WebPush      int          `json:"web_push,omitempty"`
	Mutable      bool         `json:"mutable,omitempty"`
}

type notification struct {
	Title              string `json:"title"`
	Body               string `json:"body"`
	Navigate           string `json:"navigate,omitempty"`
	Lang               string `json:"lang"`
	Tag                string `json:"tag"`
	AppBadge           string `json:"app_badge"`
	Data               data   `json:"data"`
	Timestamp          int64  `json:"timestamp"`
	RequireInteraction bool   `json:"requireInteraction,omitempty"`
	Silent             bool   `json:"silent,omitempty"`
}

type data struct {
	CP cp `json:"cp"`
}

type cp struct {
	Words    *Text       `json:"words,omitempty"`
	Forms    Forms       `json:"forms"`
	Fallback Text        `json:"fallback"`
	ID       string      `json:"id"`
	Rev      string      `json:"rev"`
	Binding  string      `json:"binding"`
	Kind     string      `json:"kind"`
	Level    string      `json:"level"`
	Action   string      `json:"action"`
	Late     Late        `json:"late"`
	Closes   [][2]string `json:"closes"`
	V        int         `json:"v"`
	Private  bool        `json:"private"`
	Locked   bool        `json:"locked"`
}

// encode writes the payload with the newest k closes entries. HTML
// escaping is off, so a byte counts as the device receives it.
func encode(in *Input, outer Text, named bool, k int) ([]byte, error) {
	c := cp{
		V: 1, ID: in.ID, Rev: strconv.FormatUint(in.Rev, 10), Binding: in.Binding, Kind: in.Kind,
		Level: in.Level, Locked: in.Locked, Private: in.Private, Late: in.Late, Forms: in.Forms,
		Fallback: in.Fallback, Action: in.Action, Closes: make([][2]string, k),
	}
	if named {
		c.Words = &in.Named
	}
	for i := range k {
		c.Closes[i] = [2]string{in.Closes[i].ID, strconv.FormatUint(in.Closes[i].Rev, 10)}
	}
	env := envelope{Notification: notification{
		Title: outer.Title, Body: outer.Body, Lang: in.Lang, Tag: in.Tag, Timestamp: in.Raised.UnixMilli(),
		RequireInteraction: in.RequireInteraction, Silent: in.Silent, AppBadge: strconv.Itoa(in.Badge),
		Data: data{CP: c},
	}}
	if in.Declarative {
		env.WebPush, env.Mutable = declarative, true
		env.Notification.Navigate = in.Origin + "/notifications/open/" + in.ID
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(env); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
