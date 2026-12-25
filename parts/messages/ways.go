package messages

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/settings"
	"github.com/cplieger/go/api"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/outbound/hook"
)

// WaysChanged is the kind of thing api.Changes tells when something was sent
// to one of the ways, or could not be.
const WaysChanged = "message_ways"

type (
	// MessageWays is a section of the settings: where messages go beside the
	// page and people's own browsers, such as a chat.
	MessageWays struct {
		To []MessageWay `json:"to" max:"20"`
	}
	// MessageWay is one place, and what it gets.
	MessageWay struct { //nolint:govet // fieldalignment: the order of the settings
		// Its number here; leave it out for a new one.
		ID   string `json:"id"`
		Name string `json:"name" min:"1" max:"100"`
		On   bool   `json:"on"`
		// Where to, http or https. A secret, since many services put the key
		// into it; messages.ways says its host.
		Address settings.Secret `json:"address,omitempty"` //nolint:modernize // the settings library asks for omitempty
		// It stands wherever {key} is written.
		Key settings.Secret `json:"key,omitempty" for:"address"` //nolint:modernize // the settings library asks for omitempty
		// One line such as "Authorization: Bearer {key}", or empty.
		Header string `json:"header" max:"500"`
		// The JSON that is sent. messages.ready_made has some to begin with,
		// and the names that can stand in it.
		Body string `json:"body" min:"2" max:"8000"`
		// Which messages. What is about one person alone never goes out.
		Which Wish `json:"which"`
		// Say also when it is over.
		Over bool `json:"over"`
	}
)

// WayFaults are the words for what can be wrong with a way. Put them into the
// app's api.Config.FieldCodes.
var WayFaults = map[string]string{
	"way_unknown_name": "It holds a name in braces that stands for nothing; messages.ready_made lists them.",
	"way_fill_in":      "CHANGE-ME stands for something only you know, such as the name of the topic.",
	"way_needed":       "The key is missing: {key} stands in one of the texts.",
	"way_not_used":     "This key would not be sent: {key} stands nowhere.",
	"way_unreachable":  "Nothing answers at this address.",
	"way_key_refused":  "The service refuses the key.",
	"way_not_found":    "The service does not know this address.",
	"way_too_many":     "The service wants fewer messages for now.",
	"way_refused":      "The service does not take this text.",
	"way_elsewhere":    "The address leads to another one. Give that one.",
	"way_their_fault":  "The service has a fault of its own.",
}

// WaySettings is that section, for an app's settings.
type WaySettings struct {
	// Section is for the calls of parts/settings.
	Section *settings.Section[MessageWays]
	kinds   []Kind
	read    string
	m       atomic.Pointer[Messages]
}

// DefineWays adds the section "ways", the same name in every app, to an app's settings, before the store is
// opened. read and edit are permissions; ask for a grave one to edit: who sets
// an address reads every message from then on. kinds are those of Config.
func DefineWays(all *settings.Settings, read, edit string, kinds []Kind) (*WaySettings, error) {
	w := &WaySettings{kinds: kinds, read: read}
	var err error
	w.Section, err = settings.Define(all, "ways", settings.Options[MessageWays]{
		About: "Where messages go beside the page, such as a chat.", Read: read, Edit: edit,
		Default: MessageWays{To: []MessageWay{}}, Check: w.check, Try: w.try, Within: w.within,
	})
	return w, err
}

func (w *MessageWay) hook() *hook.Way {
	return &hook.Way{Address: masked.NewSecret(w.Address.Text()), Key: masked.NewSecret(w.Key.Text()), Header: w.Header, Body: w.Body}
}

// wants reports whether a kind goes there. One that needs no permission is
// about one person and goes nowhere.
func (w *MessageWay) wants(k *Kind) bool { return w.On && k.Needs != "" && w.Which.wants(k) }

func (w *WaySettings) check(_ context.Context, _, next *MessageWays) (faults []settings.Fault) {
	for i := range next.To {
		way := &next.To[i]
		if f, ok := errors.AsType[*hook.FieldError](way.hook().Check()); ok {
			code := f.Code
			if code != "malformed" { // api has a word for that
				code = "way_" + code
			}
			faults = append(faults, settings.Fault{Path: fmt.Sprintf("to[%d].%s", i, f.Field), Code: code})
		}
		for j, name := range way.Which.Kinds {
			if !slices.ContainsFunc(w.kinds, func(k Kind) bool { return k.Name == name && k.Needs != "" }) {
				faults = append(faults, settings.Fault{Path: fmt.Sprintf("to[%d].which.kinds[%d]", i, j), Code: "not_allowed"})
			}
		}
	}
	return faults
}

// sameAs reports whether what is sent and where to is the same.
func (w *MessageWay) sameAs(o *MessageWay) bool {
	return w.ID == o.ID && w.Address.Text() == o.Address.Text() && w.Key.Text() == o.Key.Text() && w.Header == o.Header && w.Body == o.Body
}

func (w *MessageWays) has(one *MessageWay) bool {
	return slices.ContainsFunc(w.To, func(o MessageWay) bool { return o.sameAs(one) })
}

// try sends "It works." to the ways that are new or changed, or to all when
// none is, and says what went wrong at the field that can repair it.
func (w *WaySettings) try(ctx context.Context, old, next *MessageWays) (faults []settings.Fault) {
	m := w.m.Load()
	if m == nil {
		return nil
	}
	of := m.words.in(english)
	every := !slices.ContainsFunc(next.To, func(n MessageWay) bool { return n.On && !old.has(&n) })
	for i := range next.To {
		way := &next.To[i]
		if !way.On || !every && old.has(way) {
			continue
		}
		err := m.out.Send(ctx, way.hook(), &hook.Message{
			App: m.cfg.App, Title: m.cfg.App, Text: cmp.Or(of["try"], "It works."), Kind: "try", State: "raised",
			Level: string(Ordinary), Link: m.link("/"), Time: m.now(),
		})
		if no, ok := errors.AsType[*hook.Error](err); ok {
			field := "address"
			switch {
			case no.Code == hook.KeyRefused && way.Key.Text() != "":
				field = "key"
			case no.Code == hook.Refused:
				field = "body"
			}
			faults = append(faults, settings.Fault{Path: fmt.Sprintf("to[%d].%s", i, field), Code: "way_" + string(no.Code)})
		}
	}
	return faults
}

// within forgets the last result of a way that is another one now.
func (w *WaySettings) within(_ context.Context, tx *bolttable.Tx, old, next *MessageWays) error {
	m := w.m.Load()
	if m == nil {
		return nil
	}
	for i := range old.To {
		if next.has(&old.To[i]) {
			continue
		}
		if _, err := m.kept.results.Delete(tx, old.To[i].ID); err != nil {
			return err
		}
	}
	return tx.AfterCommit(func(context.Context) { m.tellWays() })
}

func (m *Messages) link(to string) string {
	if m.cfg.Site == "" {
		return ""
	}
	return strings.TrimSuffix(m.cfg.Site, "/") + to
}

// ---- the calls ----

type (
	// MessageWayResult is how the last message to a way went.
	MessageWayResult struct { //nolint:govet // fieldalignment: the order of the answer
		At time.Time `json:"at"`
		// Whether it was taken.
		Taken bool `json:"taken"`
		// Why not, empty when it was taken.
		Code hook.Code `json:"code,omitempty"`
		// What the service answered, 0 for nothing.
		Status int `json:"status,omitempty"`
		// With unreachable: dns, refused, reset, timeout or tls.
		Cause string `json:"cause,omitempty"`
	}
	// MessageWayState is what there is to know of a way beside its settings.
	MessageWayState struct { //nolint:govet // fieldalignment: the order of the answer
		ID   string `json:"id"`
		Host string `json:"host"`
		// Its messages and its key cross a network in the clear.
		Unencrypted bool              `json:"unencrypted"`
		Last        *MessageWayResult `json:"last,omitempty"`
	}
	// MessageWayStates lists them.
	MessageWayStates struct {
		Items []MessageWayState `json:"items"`
		// The kinds that can go out.
		Offered []Kind `json:"offered"`
	}
	// MessageReadyMade are texts to begin with.
	MessageReadyMade struct {
		Items []hook.ReadyWay `json:"items"`
		// What can stand in a text, each in its braces.
		Names []string `json:"names"`
	}
)

func (m *Messages) wayCalls() []api.Call {
	var shows []string
	if m.cfg.Changes != nil {
		shows = []string{WaysChanged}
	}
	read := m.cfg.Ways.read
	return []api.Call{
		{
			Name: "messages.ways", Method: http.MethodGet, Path: "/api/messages/ways", Needs: read, Shows: shows,
			About:  "Says for each way of the settings section ways where it leads and how the last message went, and which kinds can go out.",
			Handle: api.Do(m.wayStates),
		},
		{
			Name: "messages.ready_made", Method: http.MethodGet, Path: "/api/messages/ready-made", Needs: read,
			About: "Lists texts for common services, to begin a way with, and the names that can stand in them.",
			Handle: api.Do(func(context.Context, struct{}) (MessageReadyMade, error) {
				return MessageReadyMade{Items: hook.Ready(), Names: strings.Fields(hook.Names())}, nil
			}),
		},
	}
}

func (m *Messages) wayStates(ctx context.Context, _ struct{}) (MessageWayStates, error) {
	out := MessageWayStates{Items: []MessageWayState{}, Offered: []Kind{}}
	for _, k := range m.cfg.Kinds {
		if k.Needs != "" {
			out.Offered = append(out.Offered, k)
		}
	}
	err := m.cfg.DB.View(ctx, func(r *bolttable.ReadTx) error {
		now, err := m.cfg.Ways.Section.In(r)
		if err != nil {
			return err
		}
		for i := range now.Value.To {
			way := &now.Value.To[i]
			h := way.hook()
			one := MessageWayState{ID: way.ID, Host: h.Host(), Unencrypted: h.Unencrypted()}
			last, ok, err := m.kept.results.Get(r, way.ID)
			if err != nil {
				return err
			}
			if ok {
				one.Last = &last
			}
			out.Items = append(out.Items, one)
		}
		return nil
	})
	return out, err
}
