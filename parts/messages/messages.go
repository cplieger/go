// Package messages tells people what an app has to say to them: in the open
// page, and as a message of their browser when nobody has seen it there.
//
// An app names its kinds once and raises a message inside its own save, so
// there is none for a save that failed:
//
//	err = db.Update(ctx, func(tx *bolttable.Tx) error {
//		...
//		return told.Raise(tx, messages.Message{Kind: "main_fails", Subject: "repo 7", To: "/items/7",
//			Values: map[string]any{"name": repo.Name}})
//	})
//
// A message is a code and values, never a sentence: the page has the words, and
// gives those for the browser's own messages along when it adds a browser. Messages are for what somebody may want to act on, not for the
// health of the machine.
package messages

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/go/api"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/outbound/hook"
)

const (
	stays = 30 * 24 * time.Hour // how long a message is kept
	wait  = 10 * time.Second    // so long an open page may show it before the browser does
	stale = time.Hour           // an older one is no news any more, as after a stop
	most  = 200                 // messages in one answer, and one round of sending
)

// Changed is the kind of thing api.Changes tells when messages come or go. Its
// id is the number of the one person it is about, or there is none.
const Changed = "messages"

// MessageLevel says how much a kind matters.
type MessageLevel string

// The levels.
const (
	Urgent    MessageLevel = "urgent"    // something does not work, or somebody waits
	Important MessageLevel = "important" // worth knowing today
	Ordinary  MessageLevel = "ordinary"  // good to know
)

// Values lists the levels, the gravest first.
func (MessageLevel) Values() []string {
	return []string{string(Urgent), string(Important), string(Ordinary)}
}

// Kind is one kind of message an app has.
type Kind struct {
	Name  string       `json:"name"` // its words are message.<name>
	About string       `json:"about"`
	Level MessageLevel `json:"level"`
	// The permission to see it; empty for one that is always for one person.
	Needs string `json:"needs"`
	// Off until a person switches it on.
	Off bool `json:"off"`
	// Nobody can switch it off, as for a change of one's own sign-in. The
	// browsers show it at once, each time, whether it was seen in the page or
	// not, and also those that were just signed out: who took over somebody's
	// sign-in must not be able to keep it from them.
	Always bool `json:"always"`
}

// Message is what an app raises.
type Message struct {
	Kind string
	// What it is about. The same subject again takes the place of the older
	// message, and Settle takes it back.
	Subject string
	// Texts and numbers for its sentence, and yes or no. A sentence has no
	// place for a list: join it to one text, or it stands there as JSON.
	Values map[string]any
	// The place in the app it leads to, written as in a link: "/items/7".
	To string
	// For this person alone; 0 is everybody who holds the kind's permission.
	Person int64
}

// Config is what the app gives.
type Config struct { //nolint:govet // fieldalignment: the fields stand in the order they are read in
	DB    *bolttable.DB
	Kinds []Kind
	// The people who hold a permission now, and the person who sends a call.
	Holders  func(ctx context.Context, permission string) ([]int64, error)
	PersonOf func(ctx context.Context) int64
	Changes  *api.Changes
	Log      *slog.Logger // slog.Default when nil

	// For the browser's own messages; without Site and Sealer there are none.
	App     string // the app's name, their title
	Site    string // the https address people open the app under
	Contact string // an https or mailto address the browsers' services may use
	Sealer  *sealed.Sealer
	// The sign-in that sends a call, 0 for a key. A browser belongs to the one
	// it was added with; the app tells when that ends (Ended, SignedOut).
	SessionOf func(ctx context.Context) int64
	Proxy     func(*http.Request) (*url.URL, error) // nil goes out directly

	// The page's sentences, the file cp-message-words writes. Without it a
	// message says what its kind says about itself.
	Words []byte
	// The ways out of the app beside the browsers, such as a chat; nil for
	// none. Site is then the address its links begin with, http too.
	Ways *WaySettings
}

// Messages is an app's messages.
type Messages struct { //nolint:govet // fieldalignment: there is one
	cfg    Config
	kept   *Kept
	tell   func(person ...string) // that something changed, for one person or everybody
	push   *pusher                // nil without browser messages
	now    func() time.Time
	wake   chan struct{}
	mu     sync.Mutex
	lately map[string][]time.Time // when a kind was sent to a person or a way, for the rule of five
	words  words

	out      *hook.Sender // nil without Ways
	tellWays func()
	wakeOut  chan struct{}
	sending  map[string]bool // the ways that are being sent to
}

// New opens an app's messages and gives the calls that belong to them. Its
// Run sends the browsers' messages.
func New(ctx context.Context, kept *Kept, cfg Config) (*Messages, []api.Call, error) { //nolint:gocritic // hugeParam: called once
	switch {
	case kept == nil || cfg.DB == nil || cfg.Holders == nil || cfg.PersonOf == nil:
		return nil, nil, errors.New("messages: Config needs DB, Holders and PersonOf")
	case cfg.Log == nil:
		cfg.Log = slog.Default()
	}
	if err := checkKinds(cfg.Kinds); err != nil {
		return nil, nil, err
	}
	said, err := readWords(cfg.Words)
	if err != nil {
		return nil, nil, err
	}
	m := &Messages{
		cfg: cfg, kept: kept, tell: func(...string) {}, now: time.Now, wake: make(chan struct{}, 1), lately: map[string][]time.Time{},
		words: said, tellWays: func() {}, wakeOut: make(chan struct{}, 1), sending: map[string]bool{},
	}
	var shows []string
	if cfg.Changes != nil {
		m.tell = cfg.Changes.Kind(Changed, api.SignedIn).Changed
		shows = []string{Changed}
	}
	if cfg.Site != "" && cfg.Sealer != nil {
		if cfg.SessionOf == nil {
			return nil, nil, errors.New("messages: browser messages need SessionOf, or a browser that is signed out goes on showing them")
		}
		if m.push, err = newPusher(ctx, m); err != nil {
			return nil, nil, err
		}
	}
	calls := m.calls(shows)
	if cfg.Ways != nil {
		m.out = hook.New(cfg.App, cfg.Proxy)
		if cfg.Changes != nil {
			changed := cfg.Changes.Kind(WaysChanged, cfg.Ways.read)
			m.tellWays = func() { changed.Changed() }
		}
		cfg.Ways.m.Store(m)
		calls = append(calls, m.wayCalls()...)
	}
	return m, calls, nil
}

func checkKinds(all []Kind) error {
	seen := map[string]bool{}
	for _, k := range all {
		if k.Name == "" || seen[k.Name] || !slices.Contains(k.Level.Values(), string(k.Level)) {
			return fmt.Errorf("messages: the kind %q needs a name of its own and a level", k.Name)
		}
		seen[k.Name] = true
	}
	return nil
}

func (m *Messages) kind(name string) (Kind, bool) {
	for _, k := range m.cfg.Kinds {
		if k.Name == name {
			return k, true
		}
	}
	return Kind{}, false
}

// Raise puts a message into the app's save. It is told once that is on the
// disk. An error is the store's. A mistake in the message is only logged, since
// it is no reason to lose what the app saves: without its kind or its person
// the message is left out, and one that leads nowhere leads to the start.
func (m *Messages) Raise(tx *bolttable.Tx, msg Message) error {
	k, ok := m.kind(msg.Kind)
	switch {
	case !ok:
		m.cfg.Log.Error("a message was left out: there is no such kind", "kind", msg.Kind)
		return nil
	case k.Needs == "" && msg.Person == 0:
		m.cfg.Log.Error("a message was left out: its kind is for one person, and Person is not set", "kind", msg.Kind)
		return nil
	case !inside(msg.To):
		m.cfg.Log.Error("a message leads to the start: To is no place in the app, written as in a link", "kind", msg.Kind)
		msg.To = "/"
	}
	id, err := m.kept.rows.NextID(tx)
	if err != nil {
		return err
	}
	now := m.now()
	values := plain(msg.Values)
	err = m.raiseOut(tx, &k, &msg, values, now)
	if err != nil {
		return err
	}
	r := &row{ID: id, Kind: msg.Kind, Subject: msg.Subject, Values: values, To: msg.To, Person: msg.Person, At: now, Due: now.Add(wait)}
	if k.Always {
		r.Due = now
	}
	late, err := m.drop(tx, msg.Kind, msg.Subject, msg.Person)
	if err != nil {
		return err
	}
	if !late.IsZero() && late.Before(r.Due) {
		r.Due = late // the same again and again must not put it off for ever
	}
	err = m.kept.rows.Put(tx, id, r)
	if err != nil {
		return err
	}
	return m.after(tx)
}

// plain gives values the store and the page can take: a text, a number or yes
// and no as it is, a list as its JSON, and "?" for what has none.
func plain(values map[string]any) map[string]any {
	out := make(map[string]any, len(values))
	for name, v := range values {
		if raw, err := json.Marshal(v); err != nil {
			v = "?" // printing it could go on for ever
		} else if bytes.ContainsAny(raw[:1], "[{") {
			v = string(raw)
		}
		out[name] = v
	}
	return out
}

// Settle takes a message back because what it was about is over. No error
// when there is none.
func (m *Messages) Settle(tx *bolttable.Tx, kind, subject string) error {
	if _, err := m.drop(tx, kind, subject, 0); err != nil {
		return err
	}
	if err := m.settleOut(tx, kind, subject); err != nil {
		return err
	}
	return m.after(tx)
}

// Forget takes away everything of a person who is no longer there.
func (m *Messages) Forget(tx *bolttable.Tx, person int64) error {
	var gone []uint64
	if err := m.kept.rows.Scan(tx.Read(), bolttable.Range{}, func(id uint64, r *row) (bool, error) {
		if r.Person == person {
			gone = append(gone, id)
		}
		return true, nil
	}); err != nil {
		return err
	}
	for _, id := range gone {
		if _, err := m.kept.rows.Delete(tx, id); err != nil {
			return err
		}
	}
	if _, err := m.kept.wishes.Delete(tx, uint64(person)); err != nil { //nolint:gosec // G115: numbers of people are positive
		return err
	}
	return m.dropDevices(tx, func(d *device) bool { return d.Person == person }) // what they saw ends by itself
}

// drop deletes the messages of a subject; person 0 is everybody's. It answers
// when the browsers would have shown one that they have not shown yet.
func (m *Messages) drop(tx *bolttable.Tx, kind, subject string, person int64) (due time.Time, _ error) {
	var gone []uint64
	err := m.kept.bySubject.Scan(tx.Read(), bolttable.Range{Prefix: subjectKey(kind, subject)}, func(h bolttable.IndexHit[uint64]) (bool, error) {
		if r, ok, err := m.kept.rows.Get(tx.Read(), h.RowKey); err != nil {
			return false, err
		} else if ok && (person == 0 || r.Person == person) {
			gone, due = append(gone, h.RowKey), r.Due
		}
		return true, nil
	})
	for _, id := range gone {
		if err == nil {
			_, err = m.kept.rows.Delete(tx, id)
		}
	}
	return due, err
}

func (m *Messages) after(tx *bolttable.Tx) error {
	return tx.AfterCommit(func(context.Context) {
		m.tell()
		m.stir()
		m.stirOut()
	})
}

// stir wakes the sender.
func (m *Messages) stir() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// inside reports whether to is a place in the app and nothing else: never
// another site, also not one hidden in an address a browser reads its own way.
func inside(to string) bool {
	if !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.ContainsAny(to, "\\\t\r\n") || strings.HasPrefix(to, "/api/") {
		return false
	}
	u, err := url.Parse(to)
	return err == nil && u.Host == "" && u.Scheme == ""
}

// ---- what a person wants ----

// MessageChoice is how much somebody wants to hear.
type MessageChoice string

// Values lists the choices.
func (MessageChoice) Values() []string {
	return []string{"all", string(Important), string(Urgent), "own"}
}

// Wish is what one person wants to be told, in the page and by the browser alike.
type Wish struct {
	// all, important and more, only urgent, or kind by kind.
	Choice MessageChoice `json:"choice"`
	// The kinds switched on, for the choice own.
	Kinds []string `json:"kinds" max:"200"`
}

func (w *Wish) wants(k *Kind) bool {
	switch {
	case k.Always:
		return true
	case w.Choice == "own":
		return slices.Contains(w.Kinds, k.Name)
	case w.Choice == "urgent":
		return !k.Off && k.Level == Urgent
	case w.Choice == "important":
		return !k.Off && k.Level != Ordinary
	}
	return !k.Off
}

func (m *Messages) wish(r *bolttable.ReadTx, person int64) (Wish, error) {
	w, ok, err := m.kept.wishes.Get(r, uint64(person)) //nolint:gosec // G115: numbers of people are positive
	if err == nil && !ok {
		w = Wish{Choice: "all", Kinds: []string{}}
	}
	return w, err
}

// ---- the calls ----

type (
	// MessageShown is a message as a page gets it.
	MessageShown struct { //nolint:govet // fieldalignment: the order of the answer
		ID     uint64         `json:"id"`
		Kind   string         `json:"kind"`
		Level  MessageLevel   `json:"level"`
		Values map[string]any `json:"values"`
		To     string         `json:"to"`
		At     time.Time      `json:"at"`
		Seen   bool           `json:"seen"`
	}
	// MessageList is what is there for the caller, the newest first.
	MessageList struct { //nolint:govet // fieldalignment: the order of the answer
		Items  []MessageShown `json:"items"`
		Total  int            `json:"total"`
		Next   *string        `json:"next"` // always null: they end by themselves
		Unseen int            `json:"unseen"`
	}
	// MessageWish is what the caller wants to be told, and what there is.
	MessageWish struct {
		Wish
		Offered []MessageKind `json:"offered"`
	}
	// MessageKind is a kind the caller may see.
	MessageKind struct {
		Kind
		On bool `json:"on"`
	}
	seenBody struct {
		Body struct {
			// The numbers of the messages somebody has looked at.
			IDs []uint64 `json:"ids" max:"200"`
		}
	}
	wishBody struct{ Body Wish }
)

func (m *Messages) calls(shows []string) []api.Call {
	people := []api.Code{NoPerson}
	own := []api.Call{
		{
			Name: "messages.list", Method: http.MethodGet, Path: "/api/messages", Needs: api.SignedIn, MayNeed: m.needs(), Shows: shows,
			About:  "Lists the messages for you: of the kinds you may see and want to hear of, the newest first. They end after 30 days.",
			Handle: api.Do(m.list),
		},
		{
			Name: "messages.seen", Method: http.MethodPost, Path: "/api/messages/seen", Needs: api.SignedIn, Codes: people,
			About:  "Marks messages as seen by you. One that was seen in time is not shown by your browser too.",
			Handle: api.Do(m.seen),
		},
		{
			Name: "messages.wish", Method: http.MethodGet, Path: "/api/messages/wish", Needs: api.SignedIn, MayNeed: m.needs(), Shows: shows,
			About:  "Says which messages you want, and every kind you may have.",
			Handle: api.Do(m.wishOf),
		},
		{
			Name: "messages.wish_save", Method: http.MethodPut, Path: "/api/messages/wish", Needs: api.SignedIn, MayNeed: m.needs(), Codes: people,
			About:  "Saves which messages you want, in the page and by your browser alike. What is about your own sign-in always comes.",
			Handle: api.Do(m.wishSave),
		},
	}
	if m.push != nil {
		own = append(own, m.push.calls(shows)...)
	}
	return own
}

func (m *Messages) needs() []string {
	var all []string
	for _, k := range m.cfg.Kinds {
		if k.Needs != "" && k.Needs != api.SignedIn && !slices.Contains(all, k.Needs) {
			all = append(all, k.Needs)
		}
	}
	return all
}

// permitted answers for each kind whether the caller may see it, asking once for
// each permission.
func permitted(ctx context.Context) func(k *Kind) (bool, error) {
	known := map[string]bool{"": true, api.SignedIn: true}
	return func(k *Kind) (bool, error) {
		if was, ok := known[k.Needs]; ok {
			return was, nil
		}
		err := api.May(ctx, k.Needs)
		var no *api.Error
		if err != nil && (!errors.As(err, &no) || no.Code.Status != http.StatusForbidden) {
			return false, err
		}
		known[k.Needs] = err == nil
		return err == nil, nil
	}
}

func (m *Messages) list(ctx context.Context, _ struct{}) (MessageList, error) {
	person, may := m.cfg.PersonOf(ctx), permitted(ctx)
	out := MessageList{Items: []MessageShown{}}
	err := m.cfg.DB.View(ctx, func(r *bolttable.ReadTx) error {
		w, err := m.wish(r, person)
		if err != nil {
			return err
		}
		return m.kept.rows.Scan(r, bolttable.Range{Reverse: true}, func(id uint64, x *row) (bool, error) {
			k, ok := m.kind(x.Kind)
			if ok = ok && x.isFor(person) && w.wants(&k); ok {
				ok, err = may(&k)
			}
			if err != nil || !ok {
				return err == nil, err
			}
			_, seen, err := m.kept.looked.Get(r, lookKey(person, id))
			out.add(&MessageShown{ID: id, Kind: x.Kind, Level: k.Level, Values: x.Values, To: x.To, At: x.At, Seen: seen})
			return err == nil, err
		})
	})
	return out, err
}

func (l *MessageList) add(one *MessageShown) {
	l.Total++
	if len(l.Items) == most {
		return // nobody can get at it, so it is not counted as new either
	}
	l.Items = append(l.Items, *one)
	if !one.Seen {
		l.Unseen++
	}
}

// person is who calls. A key of the app's own is nobody.
func (m *Messages) person(ctx context.Context) (int64, error) {
	if one := m.cfg.PersonOf(ctx); one > 0 {
		return one, nil
	}
	return 0, api.Refuse(NoPerson, "")
}

// NoPerson is the refusal for a key that belongs to no person.
var NoPerson = api.Code{Name: "messages_for_people", Status: http.StatusForbidden, About: "Only a person marks messages, chooses them and adds browsers."}

func (m *Messages) seen(ctx context.Context, in seenBody) (api.None, error) {
	person, err := m.person(ctx)
	if err != nil {
		return api.None{}, err
	}
	return api.None{}, m.cfg.DB.Update(ctx, func(tx *bolttable.Tx) error {
		for _, id := range in.Body.IDs {
			// One that is gone, or somebody else's, is no fault: nothing is told.
			if x, ok, err := m.kept.rows.Get(tx.Read(), id); err != nil {
				return err
			} else if !ok || !x.isFor(person) {
				continue
			}
			if err := m.kept.looked.Put(tx, lookKey(person, id), &look{At: m.now()}); err != nil {
				return err
			}
		}
		return tx.AfterCommit(func(context.Context) { m.tell(strconv.FormatInt(person, 10)) })
	})
}

func (m *Messages) wishOf(ctx context.Context, _ struct{}) (out MessageWish, err error) {
	may := permitted(ctx)
	err = m.cfg.DB.View(ctx, func(r *bolttable.ReadTx) (err error) {
		out.Wish, err = m.wish(r, m.cfg.PersonOf(ctx))
		return err
	})
	out.Offered = []MessageKind{}
	for i := range m.cfg.Kinds {
		k := &m.cfg.Kinds[i]
		ok, e := may(k)
		if err = cmp.Or(err, e); ok {
			out.Offered = append(out.Offered, MessageKind{Kind: *k, On: out.wants(k)})
		}
	}
	return out, err
}

func (m *Messages) wishSave(ctx context.Context, in wishBody) (MessageWish, error) {
	person, err := m.person(ctx)
	if err != nil {
		return MessageWish{}, err
	}
	for i, name := range in.Body.Kinds {
		if _, ok := m.kind(name); !ok {
			return MessageWish{}, api.Faulty(fmt.Sprintf("kinds[%d]", i), "not_allowed")
		}
	}
	err = m.cfg.DB.Update(ctx, func(tx *bolttable.Tx) error {
		err = m.kept.wishes.Put(tx, uint64(person), &in.Body) //nolint:gosec // G115: numbers of people are positive
		if err != nil {
			return err
		}
		return tx.AfterCommit(func(context.Context) { m.tell(strconv.FormatInt(person, 10)) })
	})
	if err != nil {
		return MessageWish{}, err
	}
	return m.wishOf(ctx, struct{}{})
}
