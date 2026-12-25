package messages

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/go/api"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/core/textsafe"
	"github.com/cplieger/go/outbound/webpush"
)

const (
	keyRow     = "push"
	keyPurpose = sealed.Purpose("messages/push-key")
	subPurpose = sealed.Purpose("messages/browser")

	devicesMost = 20
	sameKind    = 5 // of one kind to one person within ten minutes; then one that says "more"
	sameWithin  = 10 * time.Minute
	lastWords   = 15 * time.Minute // so long a browser that was signed out hears why: every try fits in
	atOnce      = 4                // messages on their way to one browsers' service at a time
)

// device is a browser that shows messages for one person.
type device struct { //nolint:govet // fieldalignment: the fields stand in the order they are read in
	Person  int64  `json:"person"`
	Session int64  `json:"session,omitempty"` // the sign-in it was added with
	Host    string `json:"host"`              // the browser's service
	Sub     string `json:"sub"`               // its address there and its keys, sealed: never told, never logged
	Name    string `json:"name"`
	Private bool   `json:"private,omitempty"`
	Lang    string `json:"lang"`
	// The page's own sentences for messages, in the language of this browser.
	Words map[string]string `json:"words"`
	Added time.Time         `json:"added"`
	// Signed out, it still hears until then of changes of the sign-in.
	Last time.Time `json:"last,omitzero"`
}

// hears reports whether a browser may show a kind now.
func (d *device) hears(k *Kind, now time.Time) bool {
	return d.Last.IsZero() || k.Always && now.Before(d.Last)
}

type sender interface {
	PublicKey() string
	Send(ctx context.Context, sub webpush.Subscription, m webpush.Message) (webpush.Result, error)
}

type pusher struct { //nolint:govet // fieldalignment: there is one
	*Messages
	out   sender
	tags  []byte                   // the key of the messages' names
	pause []time.Duration          // before each try
	rooms map[string]chan struct{} // the messages on their way, by service
}

func newPusher(ctx context.Context, m *Messages) (*pusher, error) {
	site, err := url.Parse(m.cfg.Site)
	if err != nil || site.Scheme != "https" || site.Host == "" || site.Path != "" && site.Path != "/" || site.RawQuery != "" {
		return nil, errors.New("messages: Site is the https address of the app, with no path")
	}
	m.cfg.Site = "https://" + site.Host
	key, err := m.key(ctx)
	if err != nil {
		return nil, err
	}
	out, err := webpush.New(webpush.Config{Key: key, Contact: m.cfg.Contact, Proxy: m.cfg.Proxy})
	if err != nil {
		return nil, fmt.Errorf("messages: %w", err)
	}
	raw, err := key.Bytes()
	if err != nil {
		return nil, err
	}
	tags, err := hkdf.Key(sha256.New, raw, nil, "messages/names", 32)
	if err != nil {
		return nil, err
	}
	return &pusher{Messages: m, out: out, tags: tags, pause: []time.Duration{0, 10 * time.Second, time.Minute, 10 * time.Minute}, rooms: map[string]chan struct{}{}}, nil
}

// key opens the app's own key for the browsers' services. When there is none
// that opens, as after a copy was brought back, it makes one: the browsers of
// the old one are of no use then, and each person adds theirs anew.
func (m *Messages) key(ctx context.Context) (key *ecdsa.PrivateKey, _ error) {
	err := m.cfg.DB.Update(ctx, func(tx *bolttable.Tx) error {
		old, ok, err := m.kept.own.Get(tx.Read(), keyRow)
		if err != nil {
			return err
		}
		if ok {
			var raw []byte
			if raw, err = m.cfg.Sealer.Open(keyPurpose, old); err == nil {
				key, err = ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
			}
			if !errors.Is(err, sealed.ErrInvalid) {
				return err
			}
			m.cfg.Log.Warn("the key for browser messages does not open, so there is a new one and every device must be added again")
		}
		key, err = m.newKey(tx)
		return err
	})
	return key, err
}

func (m *Messages) newKey(tx *bolttable.Tx) (*ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	raw, err := key.Bytes()
	if err != nil {
		return nil, err
	}
	text, err := m.cfg.Sealer.Seal(keyPurpose, raw)
	if err != nil {
		return nil, err
	}
	err = m.dropDevices(tx, func(*device) bool { return true })
	if err != nil {
		return nil, err
	}
	err = m.kept.own.Put(tx, keyRow, &text)
	if err != nil {
		return nil, err
	}
	return key, tx.Filled(m.kept.browsers)
}

// Ended takes away the browsers whose sign-in was ended by hand, by the
// numbers of these sign-ins. A sign-in that ran out keeps its browser. For a
// quarter of an hour they still show what is about the sign-in itself. After an
// error they go on showing everything: call it again, twice does no harm.
func (m *Messages) Ended(sessions []int64) error {
	return m.signedOut(func(d *device) bool { return d.Session != 0 && slices.Contains(sessions, d.Session) })
}

// SignedOut takes away all browsers of a person who was signed out
// everywhere, but the one of the sign-in that stays, 0 for none. That one may
// have run out long ago, as on a phone that was lost. An error is as in Ended.
func (m *Messages) SignedOut(person, except int64) error {
	return m.signedOut(func(d *device) bool { return d.Person == person && (except == 0 || d.Session != except) })
}

func (m *Messages) signedOut(which func(*device) bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := m.cfg.DB.Update(ctx, func(tx *bolttable.Tx) error {
		all, err := m.devicesThat(tx.Read(), func(d *device) bool { return d.Last.IsZero() && which(d) })
		for i := range all {
			if err == nil {
				all[i].Last = m.now().Add(lastWords)
				err = m.kept.devices.Put(tx, all[i].id, &all[i].device)
			}
		}
		if err != nil {
			return err
		}
		return tx.AfterCommit(func(context.Context) { m.tell() })
	})
	if err != nil {
		return fmt.Errorf("messages: browsers that were signed out may still show messages: %w", err)
	}
	return nil
}

func (m *Messages) dropDevices(tx *bolttable.Tx, which func(*device) bool) error {
	gone, err := m.devicesThat(tx.Read(), which)
	for i := range gone {
		if err == nil {
			_, err = m.kept.devices.Delete(tx, gone[i].id)
		}
	}
	return err
}

type found struct { //nolint:govet // fieldalignment: twenty at most
	id string
	device
}

// devicesThat lists devices, the oldest first.
func (m *Messages) devicesThat(r *bolttable.ReadTx, which func(*device) bool) (all []found, err error) {
	err = m.kept.devices.Scan(r, bolttable.Range{}, func(id string, d *device) (bool, error) {
		if which(d) {
			all = append(all, found{id, *d})
		}
		return true, nil
	})
	slices.SortFunc(all, func(a, b found) int { return a.Added.Compare(b.Added) })
	return all, err
}

// ---- the calls ----

type (
	// MessageKey is what a browser needs to take messages from this app.
	MessageKey struct {
		Key string `json:"key"`
	}
	// MessageDevice is a browser that shows your messages.
	MessageDevice struct { //nolint:govet // fieldalignment: the order of the answer
		ID      string    `json:"id"` // the SHA-256 of its endpoint, in hexadecimal
		Name    string    `json:"name"`
		Private bool      `json:"private"`
		Added   time.Time `json:"added"`
		// Whether it was added with the sign-in that asks. A browser of the
		// caller's own says so anew when not.
		SameSignIn bool `json:"same_sign_in"`
	}
	// MessageDevices lists them.
	MessageDevices struct {
		Items []MessageDevice `json:"items"`
	}
	addBody struct {
		Body struct { //nolint:govet // fieldalignment: the order of the body
			// The three texts of the browser's PushSubscription.
			Endpoint string `json:"endpoint" max:"2000"`
			P256dh   string `json:"p256dh" max:"200"`
			Auth     string `json:"auth" max:"200"`
			// Such as "Firefox on Windows".
			Name string `json:"name" min:"1" max:"100"`
			// Says there only what kind of thing it is, and no names. Left out,
			// it stays as it is, and a browser that is not known shows none.
			Private *bool  `json:"private,omitempty"`
			Lang    string `json:"lang" min:"2" max:"35"`
			// The page's sentences: for each kind one with {name} for a value,
			// and as "<kind>.name" one without any; "other" for a kind it does
			// not know, "more" for the rest of many, and "try".
			Words map[string]string `json:"words"`
		}
	}
	deviceRef struct {
		ID string `path:"id"`
	}
	// MessageTried says how a trial went.
	MessageTried struct {
		// sent, gone (the browser takes none any more) or failed.
		Result MessageTry `json:"result"`
	}
	// MessageTry is the end of a trial.
	MessageTry string
)

// Values lists the ends.
func (MessageTry) Values() []string { return []string{sent, gone, failed} }

// The ends of a send.
const sent, gone, failed = "sent", "gone", "failed"

func (p *pusher) calls(shows []string) []api.Call {
	noDevice := []api.Code{NoDevice, NoPerson, NoSignIn}
	return []api.Call{
		{
			Name: "messages.key", Method: http.MethodGet, Path: "/api/messages/key", Needs: api.SignedIn,
			About:  "Reads the public key a browser needs to take messages from this app.",
			Handle: api.Do(func(context.Context, struct{}) (MessageKey, error) { return MessageKey{p.out.PublicKey()}, nil }),
		},
		{
			Name: "messages.devices", Method: http.MethodGet, Path: "/api/messages/devices", Needs: api.SignedIn, Shows: shows,
			About:  "Lists the browsers that show your messages.",
			Handle: api.Do(p.devices),
		},
		{
			Name: "messages.device_add", Method: http.MethodPost, Path: "/api/messages/devices", Needs: api.SignedIn, Codes: []api.Code{NoPerson, NoSignIn, TooManyDevices},
			About:  "Adds a browser, or tells anew about one that is there. It belongs to whoever added it last.",
			Handle: api.Do(p.add),
		},
		{
			Name: "messages.device_remove", Method: http.MethodDelete, Path: "/api/messages/devices/{id}", Needs: api.SignedIn, Codes: []api.Code{NoPerson, NoSignIn},
			About: "Removes a browser of yours. No error when it is gone already.", Handle: api.Do(p.remove),
		},
		{
			Name: "messages.device_try", Method: http.MethodPost, Path: "/api/messages/devices/{id}/try", Needs: api.SignedIn, Codes: noDevice,
			About: "Sends a message to a browser of yours now, to see that it arrives.", Handle: api.Do(p.try),
		},
	}
}

// NoDevice is the refusal for a browser that is not one of the caller's.
var NoDevice = api.Code{Name: "message_device_not_found", Status: http.StatusNotFound, About: "List your devices: it may have been removed."}

// NoSignIn is the refusal for a key: its browser would go on showing messages
// when the key is withdrawn, and more than the key may see.
var NoSignIn = api.Code{Name: "messages_need_sign_in", Status: http.StatusForbidden, About: "Only somebody who is signed in adds, tries and removes browsers, not a key."}

// TooManyDevices is the refusal for one browser too many. None makes room for
// it, or a few made-up ones would push the real ones out.
var TooManyDevices = api.Code{Name: "message_devices_full", Status: http.StatusConflict, About: "You have 20 browsers. Remove one first, or wait a quarter of an hour when many were just signed out."}

// signedIn is the person who calls, by a sign-in and not a key.
func (p *pusher) signedIn(ctx context.Context) (int64, error) {
	person, err := p.person(ctx)
	if err == nil && p.cfg.SessionOf(ctx) == 0 {
		err = api.Refuse(NoSignIn, "")
	}
	return person, err
}

func deviceID(endpoint string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(endpoint))) }

func (p *pusher) add(ctx context.Context, in addBody) (MessageDevice, error) { //nolint:gocritic // hugeParam: the form of api.Do
	b := &in.Body
	person, err := p.signedIn(ctx)
	if err != nil {
		return MessageDevice{}, err
	}
	sub := webpush.Subscription{Endpoint: b.Endpoint, P256dh: b.P256dh, Auth: b.Auth}
	service, err := webpush.CheckSubscription(sub)
	if err != nil {
		return MessageDevice{}, api.Faulty("endpoint", "malformed")
	}
	shut, err := p.shut(sub)
	if err != nil {
		return MessageDevice{}, err
	}
	d := &device{
		Person: person, Session: p.cfg.SessionOf(ctx), Host: service.Host, Sub: shut,
		Name: textsafe.Line(b.Name, 100), Private: b.Private == nil || *b.Private, Lang: b.Lang, Words: p.words(b.Words), Added: p.now(),
	}
	id := deviceID(b.Endpoint)
	err = p.cfg.DB.Update(ctx, func(tx *bolttable.Tx) error {
		if e := p.place(tx, id, d, b.Private == nil); e != nil {
			return e
		}
		return tx.AfterCommit(func(context.Context) { p.tell(strconv.FormatInt(person, 10)) })
	})
	return d.shown(id, d.Session), err
}

// place stores a browser. The choice of names stays when it is known and left
// out, also for one that was signed out.
func (p *pusher) place(tx *bolttable.Tx, id string, d *device, asItIs bool) error {
	was, ok, err := p.kept.devices.Get(tx.Read(), id)
	if err != nil {
		return err
	}
	ok = ok && was.Person == d.Person
	if ok && asItIs {
		d.Private = was.Private
	}
	if ok && was.Last.IsZero() {
		d.Added = was.Added
	} else if err := p.room(tx, d.Person); err != nil {
		return err
	}
	return p.kept.devices.Put(tx, id, d)
}

// room refuses one browser too many. Those that only hear the last words count
// for themselves, or somebody could fill the store by signing out and in.
func (p *pusher) room(tx *bolttable.Tx, person int64) error {
	inUse := 0
	all, err := p.devicesThat(tx.Read(), func(d *device) bool {
		if d.Person == person && d.Last.IsZero() {
			inUse++
		}
		return d.Person == person && (d.Last.IsZero() || p.now().Before(d.Last))
	})
	if err == nil && (inUse >= devicesMost || len(all) >= 2*devicesMost) {
		err = api.Refuse(TooManyDevices, "")
	}
	return err
}

// words takes the sentences there is a use for.
func (p *pusher) words(given map[string]string) map[string]string {
	out := map[string]string{}
	take := func(name string) {
		if w := textsafe.Line(given[name], 300); w != "" {
			out[name] = w
		}
	}
	take("other")
	take("more")
	take("try")
	for _, k := range p.cfg.Kinds {
		take(k.Name)
		take(k.Name + ".name")
	}
	return out
}

// shut seals the address and the keys of a browser, and subscription opens them.
func (p *pusher) shut(sub webpush.Subscription) (string, error) {
	raw, err := json.Marshal(sub)
	if err != nil {
		return "", err
	}
	return p.cfg.Sealer.Seal(subPurpose, raw)
}

func (p *pusher) subscription(d *device) (sub webpush.Subscription, err error) {
	raw, err := p.cfg.Sealer.Open(subPurpose, d.Sub)
	if err == nil {
		err = json.Unmarshal(raw, &sub)
	}
	return sub, err
}

func (d *device) shown(id string, session int64) MessageDevice {
	return MessageDevice{ID: id, Name: d.Name, Private: d.Private, Added: d.Added, SameSignIn: d.Session == session}
}

func (p *pusher) devices(ctx context.Context, _ struct{}) (out MessageDevices, err error) {
	out.Items = []MessageDevice{}
	err = p.cfg.DB.View(ctx, func(r *bolttable.ReadTx) error {
		person := p.cfg.PersonOf(ctx)
		all, e := p.devicesThat(r, func(d *device) bool { return d.Person == person && d.Last.IsZero() })
		for i := range all {
			out.Items = append(out.Items, all[i].shown(all[i].id, p.cfg.SessionOf(ctx)))
		}
		return e
	})
	return out, err
}

// mine reads a device of a person's.
func (p *pusher) mine(ctx context.Context, id string, person int64) (d device, ok bool, err error) {
	err = p.cfg.DB.View(ctx, func(r *bolttable.ReadTx) error {
		d, ok, err = p.kept.devices.Get(r, id)
		ok = ok && d.Person == person && d.Last.IsZero()
		return err
	})
	return d, ok, err
}

func (p *pusher) remove(ctx context.Context, in deviceRef) (api.None, error) {
	person, err := p.signedIn(ctx)
	if err != nil {
		return api.None{}, err
	}
	return api.None{}, p.forget(ctx, in.ID, person)
}

// forget removes a browser while it is still this person's.
func (p *pusher) forget(ctx context.Context, id string, person int64) error {
	return p.cfg.DB.Update(ctx, func(tx *bolttable.Tx) error {
		d, ok, err := p.kept.devices.Get(tx.Read(), id)
		if err != nil || !ok || d.Person != person {
			return err
		}
		if _, err := p.kept.devices.Delete(tx, id); err != nil {
			return err
		}
		return tx.AfterCommit(func(context.Context) { p.tell(strconv.FormatInt(person, 10)) })
	})
}

func (p *pusher) try(ctx context.Context, in deviceRef) (MessageTried, error) {
	person, err := p.signedIn(ctx)
	if err != nil {
		return MessageTried{}, err
	}
	d, ok, err := p.mine(ctx, in.ID, person)
	if err != nil {
		return MessageTried{}, err
	}
	if !ok {
		return MessageTried{}, api.Refuse(NoDevice, "")
	}
	free, ok := p.turn(ctx, d.Host)
	if !ok {
		return MessageTried{failed}, nil
	}
	defer free()
	end, _ := p.send(ctx, &found{in.ID, d}, p.pack(&d, &shown{body: d.Words["try"], to: "/", tag: "try"}), webpush.UrgencyHigh, "try")
	return MessageTried{end}, nil
}

// ---- sending ----

// Run sends the browsers' messages until ctx ends. Without browser messages
// it only waits.
func (m *Messages) Run(ctx context.Context) error {
	if m.push == nil {
		<-ctx.Done()
		return nil
	}
	return m.push.run(ctx)
}

func (p *pusher) run(ctx context.Context) error {
	p.resume(ctx)
	for {
		next, err := p.round(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			p.cfg.Log.Error("messages for browsers could not be read; trying again in a minute", "err", err)
			next = time.Minute
		}
		t := time.NewTimer(next)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-p.wake:
		case <-t.C:
		}
		t.Stop()
	}
}

// resume makes due again what was on its way when the app last stopped. A
// browser that had it already puts the same message in the place of the first.
func (p *pusher) resume(ctx context.Context) {
	err := p.cfg.DB.Update(ctx, func(tx *bolttable.Tx) error {
		soon := p.now().Add(wait)
		ids, _, err := p.dueUntil(tx, soon.Add(stale))
		for _, id := range ids {
			if err == nil {
				err = p.setDue(tx, id, func(was time.Time) bool { return was.After(soon) }, soon)
			}
		}
		return err
	})
	if err != nil {
		p.cfg.Log.Error("messages that were on their way to browsers may be missing there", "err", err)
	}
}

// round begins to send what is due and says how long nothing more will be.
func (p *pusher) round(ctx context.Context) (next time.Duration, _ error) {
	var due []row
	now := p.now()
	until := now.Add(stale)
	err := p.cfg.DB.Update(ctx, func(tx *bolttable.Tx) (err error) {
		due, next, err = p.take(tx, now, until)
		return err
	})
	if err != nil {
		return 0, err
	}
	for i := range due {
		go p.spread(ctx, &due[i], until)
	}
	return next, nil
}

// take gives what is due and puts it off until a time when it is no news any
// more: only the end of the sending takes that away, so nothing is forgotten
// when the app dies meanwhile.
func (p *pusher) take(tx *bolttable.Tx, now, until time.Time) (due []row, next time.Duration, err error) {
	ids, next, err := p.dueUntil(tx, now)
	for _, id := range ids {
		if err != nil {
			break
		}
		var r row
		if r, _, err = p.kept.rows.Get(tx.Read(), id); err != nil {
			break
		}
		to := until
		if now.Sub(r.At) >= stale {
			to = time.Time{}
		} else {
			due = append(due, r)
		}
		err = p.setDue(tx, id, func(time.Time) bool { return true }, to)
	}
	return due, next, err
}

func (p *pusher) dueUntil(tx *bolttable.Tx, until time.Time) (ids []uint64, next time.Duration, err error) {
	next = time.Hour
	err = p.kept.byDue.Scan(tx.Read(), bolttable.Range{}, func(h bolttable.IndexHit[uint64]) (bool, error) {
		at := time.Unix(0, int64(binary.BigEndian.Uint64(h.IndexKey))) //nolint:gosec // G115: written by dueKey
		if at.After(until) {
			next = min(next, at.Sub(until))
			return false, nil
		}
		ids = append(ids, h.RowKey)
		return len(ids) < most, nil
	})
	if len(ids) == most {
		next = 0
	}
	return ids, next, err
}

func (p *pusher) setDue(tx *bolttable.Tx, id uint64, when func(was time.Time) bool, to time.Time) error {
	r, ok, err := p.kept.rows.Get(tx.Read(), id)
	if err != nil || !ok || !when(r.Due) {
		return err // taken back, or raised anew
	}
	r.Due = to
	return p.kept.rows.Put(tx, id, &r)
}

// spread sends one message to every browser of everybody it is for, and marks
// it as done when each of them has it, or takes none.
func (p *pusher) spread(ctx context.Context, r *row, until time.Time) {
	to := time.Time{}
	if err := p.each(ctx, r); err != nil {
		p.cfg.Log.Error("a message did not go to the browsers yet; trying again in a minute", "kind", r.Kind, "err", err)
		to = p.now().Add(time.Minute)
	}
	if ctx.Err() != nil {
		return // the next start goes on with it
	}
	err := p.cfg.DB.Update(ctx, func(tx *bolttable.Tx) error {
		return p.setDue(tx, r.ID, func(was time.Time) bool { return was.Equal(until) }, to)
	})
	if err != nil {
		p.cfg.Log.Error("a message may go to the browsers twice", "kind", r.Kind, "err", err)
	}
	if !to.IsZero() {
		p.stir()
	}
}

func (p *pusher) each(ctx context.Context, r *row) error {
	k, ok := p.kind(r.Kind)
	if !ok {
		return nil
	}
	people, err := p.audience(ctx, &k, r)
	if err != nil {
		return err
	}
	var all sync.WaitGroup
	defer all.Wait()
	for _, person := range people {
		var devices []found
		if err := p.cfg.DB.View(ctx, func(t *bolttable.ReadTx) (err error) {
			devices, err = p.devicesThat(t, func(d *device) bool { return d.Person == person && d.hears(&k, p.now()) })
			return err
		}); err != nil {
			return err
		}
		nth := sync.OnceValue(func() int { return p.count(person, k.Name) })
		for i := range devices {
			all.Go(func() {
				p.deliver(ctx, &parcel{device: devices[i].id, host: devices[i].Host, person: person, kind: &k, row: r, nth: nth})
			})
		}
	}
	return nil
}

// audience is who may get a message, asked anew each time one is sent.
func (p *pusher) audience(ctx context.Context, k *Kind, r *row) ([]int64, error) {
	all, err := p.cfg.Holders(ctx, cmp.Or(k.Needs, api.SignedIn)) // nobody whose account is off
	if err != nil || r.Person == 0 {
		return all, err
	}
	return slices.DeleteFunc(slices.Clone(all), func(one int64) bool { return one != r.Person }), nil
}

// count says the how many-th of a kind this is for a person lately.
func (p *pusher) count(person int64, kind string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	for key, at := range p.lately {
		at = slices.DeleteFunc(at, func(t time.Time) bool { return now.Sub(t) >= sameWithin })
		if p.lately[key] = at; len(at) == 0 {
			delete(p.lately, key)
		}
	}
	key := fmt.Sprintf("%d %s", person, kind)
	if len(p.lately[key]) <= sameKind+1 {
		p.lately[key] = append(p.lately[key], now)
	}
	return len(p.lately[key])
}

// parcel is one message on its way to one browser.
type parcel struct {
	kind   *Kind
	row    *row
	nth    func() int // counts the message once for the person, when the first of their browsers gets it
	device string
	host   string
	person int64
}

// deliver sends one message to one browser, and a few times when its service
// does not answer.
func (p *pusher) deliver(ctx context.Context, x *parcel) {
	var asked time.Duration
	for _, pause := range p.pause {
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(pause, min(asked, stale))):
		}
		again, after := p.attempt(ctx, x)
		if !again {
			return
		}
		asked = after
	}
}

// attempt waits for its turn and then looks at everything anew: whether the
// message is still open and not seen, whether the person still may and wants
// to hear it, and what this browser may show.
func (p *pusher) attempt(ctx context.Context, x *parcel) (again bool, after time.Duration) {
	free, ok := p.turn(ctx, x.host)
	if !ok {
		return false, 0
	}
	defer free()
	people, err := p.audience(ctx, x.kind, x.row)
	if err != nil {
		p.cfg.Log.Error("who may get a message could not be read", "err", err)
		return true, 0
	}
	d, open, err := p.open(ctx, x)
	if err != nil {
		p.cfg.Log.Error("a message for a browser could not be read", "err", err)
		return true, 0
	}
	if !open || !slices.Contains(people, x.person) {
		return false, 0
	}
	s := shown{d.sentence(x.kind, x.row.Values), x.row.To, p.tagOf(x.person, x.row.Kind, x.row.Subject), ""}
	n := 0
	if !x.kind.Always {
		n = x.nth()
	}
	switch {
	case n > sameKind+1:
		return false, 0 // they were told that there are more
	case n > sameKind:
		s = shown{d.Words["more"], "/", p.tagOf(x.person, "more", x.row.Kind), ""}
	}
	if d.Last.IsZero() {
		s.unseen = p.unseen(ctx, x.person)
	}
	urgency := webpush.UrgencyNormal
	switch x.kind.Level {
	case Urgent:
		urgency = webpush.UrgencyHigh
	case Ordinary:
		urgency = webpush.UrgencyLow
	}
	end, after := p.send(ctx, &found{x.device, d}, p.pack(&d, &s), urgency, s.tag)
	return end == failed && after >= 0, after
}

// unseen is how many messages wait for a person, as messages.list counts them,
// and empty when that cannot be read: a number is worth no lost message.
func (p *pusher) unseen(ctx context.Context, person int64) string {
	theirs := map[string]bool{}
	for _, k := range p.cfg.Kinds {
		people, err := p.audience(ctx, &k, &row{})
		if err != nil {
			return ""
		}
		theirs[k.Name] = slices.Contains(people, person)
	}
	n, total := 0, 0
	err := p.cfg.DB.View(ctx, func(t *bolttable.ReadTx) error {
		w, err := p.wish(t, person)
		if err != nil {
			return err
		}
		return p.kept.rows.Scan(t, bolttable.Range{Reverse: true}, func(id uint64, r *row) (bool, error) {
			k, ok := p.kind(r.Kind)
			if !ok || !theirs[k.Name] || !r.isFor(person) || !w.wants(&k) {
				return true, nil
			}
			_, seen, err := p.kept.looked.Get(t, lookKey(person, id))
			if !seen {
				n++
			}
			total++
			return err == nil && total < most, err
		})
	})
	if err != nil {
		return ""
	}
	return strconv.Itoa(n)
}

// turn waits until few enough messages are on their way to a service, so that
// a slow one holds up nobody but its own.
func (p *pusher) turn(ctx context.Context, host string) (free func(), ok bool) {
	p.mu.Lock()
	room := p.rooms[host]
	if room == nil {
		room = make(chan struct{}, atOnce)
		p.rooms[host] = room
	}
	p.mu.Unlock()
	select {
	case room <- struct{}{}:
		return func() { <-room }, true
	case <-ctx.Done():
		return nil, false
	}
}

// open reads a browser as it is now, and whether the message is still to be
// shown there.
func (p *pusher) open(ctx context.Context, x *parcel) (d device, open bool, err error) {
	err = p.cfg.DB.View(ctx, func(t *bolttable.ReadTx) error {
		_, there, e := p.kept.rows.Get(t, x.row.ID)
		if e != nil || !there {
			return e
		}
		_, seen, e := p.kept.looked.Get(t, lookKey(x.person, x.row.ID))
		if e != nil || seen && !x.kind.Always {
			return e
		}
		w, e := p.wish(t, x.person)
		if e != nil || !w.wants(x.kind) {
			return e
		}
		d, there, e = p.kept.devices.Get(t, x.device)
		open = there && d.Person == x.person && d.hears(x.kind, p.now())
		return e
	})
	return d, open, err
}

// send posts one message. The second answer is how long the service asks to
// wait; below zero, trying again helps nothing.
func (p *pusher) send(ctx context.Context, d *found, payload []byte, urgency webpush.Urgency, tag string) (MessageTry, time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	sub, err := p.subscription(&d.device)
	if err != nil {
		p.cfg.Log.Warn("the address of a device does not open, so it must be added again", "err", err)
		return p.lost(ctx, d), 0
	}
	res, err := p.out.Send(ctx, sub, webpush.Message{Payload: payload, TTL: 24 * time.Hour, Urgency: urgency, Topic: tag})
	var no *webpush.Error
	switch {
	case errors.As(err, &no) && no.Reason != webpush.ReasonTransport && no.Reason != webpush.ReasonProxy:
		p.cfg.Log.Error("a browser message was refused before it was sent", "err", err)
		return failed, -1
	case err != nil:
		p.cfg.Log.Warn("a browser's service did not answer", "err", err)
		return failed, 0
	}
	switch res.Outcome {
	case webpush.Accepted:
		return sent, 0
	case webpush.Gone:
		return p.lost(ctx, d), 0
	case webpush.Unauthorized: // not the browser's fault, so it stays
		p.cfg.Log.Error("a browser's service does not accept who sends; is the clock of this machine right?", "host", res.Host, "status", res.Status)
		return failed, 0
	case webpush.Limited, webpush.Unavailable:
		p.cfg.Log.Warn("a browser's service is busy", "host", res.Host, "status", res.Status)
		return failed, res.RetryAfter
	default:
		p.cfg.Log.Error("a browser's service refused a message", "host", res.Host, "status", res.Status)
		return failed, -1
	}
}

// lost removes a browser that no message reaches any more.
func (p *pusher) lost(ctx context.Context, d *found) MessageTry {
	if err := p.forget(ctx, d.id, d.Person); err != nil {
		p.cfg.Log.Error("a device that takes no messages could not be removed", "err", err)
	}
	return gone
}

var hole = regexp.MustCompile(`\{\w+\}`)

// sentence fills the page's sentence for a kind. What comes from elsewhere
// stays one short line of plain characters. A browser that is to show no
// names, and a message about one's own sign-in, which stands on a locked
// screen too, say only what kind of thing it is.
func (d *device) sentence(k *Kind, values map[string]any) string {
	bare := cmp.Or(d.Words[k.Name+".name"], d.Words["other"])
	s := d.Words[k.Name]
	if s == "" || d.Private || k.Always {
		return bare
	}
	whole := true
	s = hole.ReplaceAllStringFunc(s, func(name string) string {
		v, ok := values[strings.Trim(name, "{}")]
		whole = whole && ok
		return textsafe.Line(fmt.Sprint(v), 200)
	})
	if !whole { // a page of another version
		return bare
	}
	return textsafe.Line(s, 1000)
}

// pack writes a message the way every browser reads it: Safari shows it by
// itself, the others through the page's service worker. One that is longer than
// a browser takes loses its place and the end of its text, not its reader.
func (p *pusher) pack(d *device, s *shown) []byte {
	if b := p.written(d, s); len(b) <= webpush.MaxPayload {
		return b
	}
	return p.written(d, &shown{textsafe.Line(s.body, 300), "/", s.tag, s.unseen})
}

// shown is what a browser shows: a text, the place it leads to, the name of
// the message, and the number for the app's icon, empty to leave that alone.
type shown struct{ body, to, tag, unseen string }

func (p *pusher) written(d *device, s *shown) []byte {
	type notification struct {
		Title    string `json:"title"`
		Body     string `json:"body"`
		Navigate string `json:"navigate"`
		Lang     string `json:"lang"`
		Tag      string `json:"tag"`
		AppBadge string `json:"app_badge,omitempty"`
	}
	// The number stands twice: WebKit's source reads it beside notification
	// (NotificationJSONParser.cpp), its first description shows it inside.
	b, err := json.Marshal(struct {
		Notification notification `json:"notification"`
		AppBadge     string       `json:"app_badge,omitempty"`
		WebPush      int          `json:"web_push"`
	}{notification{p.cfg.App, s.body, p.cfg.Site + s.to, d.Lang, s.tag, s.unseen}, s.unseen, 8030})
	if err != nil {
		panic(err) // texts alone: it cannot fail
	}
	return b
}

// tagOf names a message for the browser and its service, so that a newer one
// about the same takes its place: 32 characters. The service, which reads them,
// cannot find out by trying what they stand for, nor who else got the same.
func (p *pusher) tagOf(person int64, kind, subject string) string {
	name := hmac.New(sha256.New, p.tags)
	fmt.Fprintf(name, "%d ", person)
	name.Write(subjectKey(kind, subject))
	return base64.RawURLEncoding.EncodeToString(name.Sum(nil)[:24])
}

func dueKey(at time.Time) []byte {
	return binary.BigEndian.AppendUint64(nil, uint64(at.UnixNano()))
}
