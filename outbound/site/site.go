// Package site keeps an app's requests to one foreign site at the pace the
// site allows. A [Site] stands for one site and one key there; everything
// that calls it, a person's press and a job alike, passes the same Site:
//
//	s := site.New(site.Config{Name: "anilist", Every: 2 * time.Second})
//	client := &http.Client{Transport: s.Wrap(transport)}
//
// It gives each request its turn, people first ([First]). When the site says
// "too many", all wait. When it refuses the key, nothing is sent any more
// until the key changes ([Site.Restart]). It never repeats a request.
//
// Two limits that count apart, such as a site's requests and its downloads,
// are two Sites, one around the other: downloads.Wrap(requests.Wrap(t)).
package site

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"
)

// longest is the longest a site can make the app wait: a wrong number in a
// header must not silence it for a year.
const longest = 24 * time.Hour

// saveEvery is how often the count of requests is saved at most.
const saveEvery = 10 * time.Second

// Pace is what a site allows. A zero field sets no limit.
type Pace struct {
	Every  time.Duration // from the start of one request to the next
	AtOnce int           // requests at the same time
	Max    int           // requests in each Per
	Per    time.Duration // a day if Max is set and Per is not
}

// Config is what a Site is made from.
type Config struct {
	Name string // in errors and in the log
	Pace

	// Refusals is how many refusals of the key in a row stop the site, one
	// if not set. Take more where a login that ran out is refused the same
	// way as a wrong key. Until the site has taken the key, and after each
	// refusal, requests go one by one, so it never sees one refusal more.
	Refusals int
	// Read says what an answer means, [Read] if not set. A site that says
	// "wrong key" or "too many" in the content needs one of its own; it can
	// look at the content with [Peek].
	Read func(*http.Response) Answer
	// Patience is how long a request waits for a site that asked for
	// silence or whose number is used up, a minute if not set. One that
	// would wait longer fails at once with an [*Error].
	Patience time.Duration

	// KeyID changes with the key and says nothing about it, such as the
	// version of the setting that holds it. A saved stop counts only for
	// the KeyID it was saved with; without one, each start of the app tries
	// the key again.
	KeyID string
	// State is what Save got last, so that a restart forgets nothing.
	State State
	// Save, if set, is called with each change that matters, one call at a
	// time: at once when the site refuses the key, goes on or asks for a
	// silence longer than Patience, and within ten seconds for the count.
	Save func(State) error

	Log *slog.Logger // slog.Default if nil
}

// State is what a Site knows about its site, for a page, a metric, and the
// next start of the app.
type State struct {
	KeyID    string    `json:"key_id,omitempty"`
	Stopped  bool      `json:"stopped,omitempty"`  // the key was refused
	Refusals int       `json:"refusals,omitempty"` // of the key, in a row
	Until    time.Time `json:"until,omitzero"`     // the site asked for silence until then
	Since    time.Time `json:"since,omitzero"`     // when the count of Used began
	Used     int       `json:"used,omitempty"`     // requests since then
}

// The codes of an [Error].
const (
	Stopped = "site_stopped" // the site refused the key
	Waits   = "site_waits"   // the site asked for silence
	UsedUp  = "site_used_up" // as many requests as Pace.Max allows were made
)

// Error is a request that was not sent.
type Error struct {
	Site  string
	Code  string    // one of [Stopped], [Waits] and [UsedUp]
	Until time.Time // when to come again, zero for Stopped
}

func (e *Error) Error() string {
	switch e.Code {
	case Stopped:
		return e.Site + " refused the key; nothing is sent until it changes"
	case UsedUp:
		return fmt.Sprintf("the requests for %s are used up until %s", e.Site, e.Until.UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("%s asked for silence until %s", e.Site, e.Until.UTC().Format(time.RFC3339))
}

// IsTransient tells the client's retry loop not to try again: the site
// already waited as long as it may.
func (*Error) IsTransient() bool { return false }

// LogSafe marks an error whose text holds nothing of an address or a server.
func (*Error) LogSafe() {}

// NotSent marks an error of a request that never left.
func (*Error) NotSent() {}

// Kind is what an answer says about the site and the key.
type Kind int

// The kinds of answers.
const (
	Other   Kind = iota // nothing about either: not found, broken, no answer
	Good                // the site took the key
	Refused             // the site refused the key
	TooMany             // the site wants fewer requests
)

// Answer is what one request taught. Wait is how long the site wants silence
// from now on; TooMany without Wait begins with a minute and doubles.
type Answer struct {
	Kind Kind
	Wait time.Duration
}

// Site is one foreign site, for one key. Make it with [New].
type Site struct {
	name     string
	refusals int
	patience time.Duration
	read     func(*http.Response) Answer
	save     func(State) error
	log      *slog.Logger

	saving sync.Mutex // held around save, taken before mu

	mu      sync.Mutex
	pace    Pace
	state   State
	waiting [2][]*Turn // people, then the rest
	running int
	last    time.Time // when the last request started
	timer   *time.Timer
	step    int  // how often in a row TooMany came without a time
	counted bool // a save of the count is on its way
	known   bool // the site took the key after the last refusal

	// Which key and which silence it is. An answer to a request that started
	// before them says nothing about them.
	key, silence int
}

// New returns the Site of c.
func New(c Config) *Site {
	s := &Site{
		name: c.Name, refusals: max(c.Refusals, 1), patience: c.Patience,
		read: c.Read, save: c.Save, log: c.Log, state: c.State,
	}
	if s.read == nil {
		s.read = Read
	}
	if s.patience <= 0 {
		s.patience = time.Minute
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	switch {
	case c.KeyID == "":
		s.state.Stopped, s.state.Refusals = false, 0
	case c.KeyID != c.State.KeyID:
		s.state = State{}
	}
	s.state.KeyID = c.KeyID
	s.timer = time.AfterFunc(longest, s.wake)
	s.timer.Stop()
	s.SetPace(c.Pace)
	return s
}

// SetPace changes the pace, for example once a paying account is known.
func (s *Site) SetPace(p Pace) {
	if p.Max > 0 && p.Per <= 0 {
		p.Per = 24 * time.Hour
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pace = p
	s.turns()
}

// State returns what is known now.
func (s *Site) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire(time.Now())
	return s.state
}

// Restart lets a stopped site go on, with the key that keyID stands for:
// after the key was changed, or because a person wants another try with the
// same. Until the site has taken the key, one refusal stops it again.
func (s *Site) Restart(keyID string) {
	s.mu.Lock()
	if keyID != s.state.KeyID {
		s.state = State{KeyID: keyID}
		s.step = 0
	}
	s.key++
	s.known = false
	s.state.Stopped, s.state.Refusals = false, s.refusals-1
	s.turns()
	s.mu.Unlock()
	s.store()
}

type first struct{}

// First marks requests a person waits for: they go before all others.
func First(ctx context.Context) context.Context {
	return context.WithValue(ctx, first{}, true)
}

// Turn is one request's permission to go. End it, whatever happened.
type Turn struct {
	site         *Site
	deadline     time.Time     // of the request, zero if none
	ready        chan struct{} // closed once it may go or err is set
	err          error
	key, silence int
	since        time.Time // the count it is in, zero if in none
	once         sync.Once
}

// Enter waits for a turn. Without one, the error is an [*Error], or that of
// ctx. It is for what is not HTTP; requests over HTTP pass [Site.Wrap].
func (s *Site) Enter(ctx context.Context) (*Turn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	t := &Turn{site: s, ready: make(chan struct{})}
	t.deadline, _ = ctx.Deadline()
	line := 1
	if ctx.Value(first{}) != nil {
		line = 0
	}
	s.mu.Lock()
	t.key = s.key // not when it starts: the request may hold the old key
	s.waiting[line] = append(s.waiting[line], t)
	s.turns()
	s.mu.Unlock()
	select {
	case <-t.ready:
		if t.err != nil {
			return nil, t.err
		}
		return t, nil
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-t.ready: // at the same moment
		if t.err == nil {
			s.back(t)
		}
	default:
		s.waiting[line] = slices.DeleteFunc(s.waiting[line], func(o *Turn) bool { return o == t })
	}
	s.turns()
	return nil, fmt.Errorf("waiting for a turn at %s: %w", s.name, ctx.Err())
}

// End gives the turn back and tells the site what the request taught. Only
// the first call counts.
func (t *Turn) End(a Answer) {
	t.once.Do(func() {
		t.learn(a)
		t.leave(true)
	})
}

// leave gives the turn back.
func (t *Turn) leave(used bool) {
	t.site.mu.Lock()
	defer t.site.mu.Unlock()
	if used {
		t.site.running--
	} else {
		t.site.back(t)
	}
	t.site.turns()
}

// back undoes a turn that was not used.
func (s *Site) back(t *Turn) {
	s.running--
	if !t.since.IsZero() && t.since.Equal(s.state.Since) {
		s.state.Used--
	}
}

func (s *Site) wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns()
}

// turns lets go whoever may go now, refuses whoever would wait too long, and
// sets the timer for the next look. The caller holds mu.
func (s *Site) turns() {
	now := time.Now()
	s.expire(now)
	s.timer.Stop()
	for i := range s.waiting {
		for len(s.waiting[i]) > 0 {
			if hold := s.hold(); hold != nil {
				s.waiting[i] = s.patient(s.waiting[i], hold, now)
				break
			}
			if s.full() {
				return // whoever leaves, or learns that the key is good, looks again
			}
			if wait := s.last.Add(s.pace.Every).Sub(now); wait > 0 {
				s.timer.Reset(wait)
				return
			}
			s.start(s.waiting[i][0], now)
			s.waiting[i] = s.waiting[i][1:]
		}
	}
}

// full reports whether as many requests as may be are on their way: one as
// long as the site has not taken the key.
func (s *Site) full() bool {
	return s.running > 0 && (!s.known || s.pace.AtOnce > 0 && s.running >= s.pace.AtOnce)
}

// patient sends away whoever would wait too long for the end of hold, and
// looks again then if anybody is left.
func (s *Site) patient(waiting []*Turn, hold *Error, now time.Time) []*Turn {
	left := slices.DeleteFunc(waiting, func(t *Turn) bool { return t.refuse(hold, now.Add(s.patience)) })
	if len(left) > 0 {
		s.timer.Reset(hold.Until.Sub(now))
	}
	return left
}

func (s *Site) start(t *Turn, now time.Time) {
	s.running++
	s.last = now
	t.silence = s.silence
	if s.pace.Max > 0 {
		s.count(now)
		t.since = s.state.Since
	}
	close(t.ready)
}

// refuse ends the turn's waiting if hold lasts beyond latest or the
// request's own deadline.
func (t *Turn) refuse(hold *Error, latest time.Time) bool {
	if !t.deadline.IsZero() && t.deadline.Before(latest) {
		latest = t.deadline
	}
	if hold.Code != Stopped && !hold.Until.After(latest) {
		return false
	}
	t.err = hold
	close(t.ready)
	return true
}

// hold is why nothing may be sent now, nil if it may.
func (s *Site) hold() *Error {
	switch {
	case s.state.Stopped:
		return &Error{Site: s.name, Code: Stopped}
	case !s.state.Until.IsZero():
		return &Error{Site: s.name, Code: Waits, Until: s.state.Until}
	case s.pace.Max > 0 && s.state.Used >= s.pace.Max:
		return &Error{Site: s.name, Code: UsedUp, Until: s.state.Since.Add(s.pace.Per)}
	}
	return nil
}

// expire forgets what is over, and what a clock that was wrong left behind.
func (s *Site) expire(now time.Time) {
	if u := s.state.Until; !u.After(now) || u.After(now.Add(longest)) {
		s.state.Until = time.Time{}
	}
	if s.pace.Max > 0 && (s.state.Since.After(now) || !s.state.Since.Add(s.pace.Per).After(now)) {
		s.state.Since, s.state.Used = time.Time{}, 0
	}
}

func (s *Site) count(now time.Time) {
	if s.state.Used == 0 {
		s.state.Since = now.Round(0)
	}
	s.state.Used++
	if s.save != nil && !s.counted {
		s.counted = true
		time.AfterFunc(saveEvery, s.store)
	}
}

// learn takes in what a request taught, before its turn ends.
func (t *Turn) learn(a Answer) {
	s := t.site
	s.mu.Lock()
	refused := a.Kind == Refused && t.key == s.key
	switch {
	case refused:
		s.known = false
		s.state.Refusals++
		s.state.Stopped = s.state.Refusals >= s.refusals
	case a.Kind == Good && t.key == s.key && !s.state.Stopped:
		s.known = true
		s.state.Refusals = 0
	}
	if t.silence == s.silence { // else its request started before the last silence
		switch {
		case a.Kind == Good:
			s.step = 0
		case a.Kind == TooMany && a.Wait <= 0:
			a.Wait = min(time.Minute<<s.step, 15*time.Minute)
			s.step = min(s.step+1, 4)
		}
	}
	silent := false
	until := time.Now().Add(min(a.Wait, longest)).Round(0)
	if a.Kind != Refused && a.Wait > 0 && until.After(s.state.Until) {
		s.state.Until = until
		s.silence++
		silent = a.Wait > s.patience
	}
	state := s.state
	s.turns()
	s.mu.Unlock()
	switch {
	case refused:
		s.log.Warn("a site refused the key", "site", s.name, "in a row", state.Refusals, "stopped until it changes", state.Stopped)
	case silent:
		s.log.Warn("a site asked for silence", "site", s.name, "until", until)
	default:
		return
	}
	s.store()
}

// store saves the newest state, one save after the other.
func (s *Site) store() {
	if s.save == nil {
		return
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	s.mu.Lock()
	s.counted = false
	state := s.state
	s.mu.Unlock()
	if err := s.save(state); err != nil {
		s.log.Warn("the state of a site was not saved", "site", s.name, "error", err)
	}
}
