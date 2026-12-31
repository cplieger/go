package callgate_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpclient/v2"
)

const service = "opensubtitles"

var errBusy = errors.New("store busy")

// store is an in-memory DisableStore whose hasher fingerprints a credential
// as "fp:" and its text. Each fault field fails its calls while set.
type store struct {
	recs    map[string][]callgate.Record
	readErr error
	putErr  error
	hashErr error
	puts    int // PutDisable calls, failed ones included
	mu      sync.Mutex
}

var _ callgate.DisableStore = (*store)(nil)

func newStore() *store { return &store{recs: map[string][]callgate.Record{}} }

func (s *store) fault(field *error, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*field = err
}

func (s *store) Disables(_ context.Context, gate string) ([]callgate.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readErr != nil {
		return nil, s.readErr
	}
	return slices.Clone(s.recs[gate]), nil
}

func (s *store) PutDisable(_ context.Context, gate string, r callgate.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts++
	if s.putErr != nil {
		return s.putErr
	}
	s.recs[gate] = append(s.recs[gate], r)
	return nil
}

func (s *store) DeleteDisable(_ context.Context, gate, fingerprint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.putErr != nil {
		return s.putErr
	}
	s.recs[gate] = slices.DeleteFunc(s.recs[gate], func(r callgate.Record) bool { return r.Fingerprint == fingerprint })
	if len(s.recs[gate]) == 0 {
		delete(s.recs, gate)
	}
	return nil
}

func (s *store) Hash(_ context.Context, c masked.Secret) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hashErr != nil {
		return "", s.hashErr
	}
	return "fp:" + c.Reveal(), nil
}

func (s *store) Verify(_ context.Context, fp string, c masked.Secret) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hashErr != nil {
		return false, s.hashErr
	}
	return fp == "fp:"+c.Reveal(), nil
}

func (s *store) record(t *testing.T) (callgate.Record, bool) {
	t.Helper()
	return s.named(service)
}

// putCalls is how many times PutDisable ran.
func (s *store) putCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.puts
}

// named is the newest record kept under the gate name gate.
func (s *store) named(gate string) (callgate.Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs := s.recs[gate]
	if len(recs) == 0 {
		return callgate.Record{}, false
	}
	return recs[len(recs)-1], true
}

// fingerprints lists the fingerprints of gate's records, oldest first.
func (s *store) fingerprints(gate string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var fps []string
	for _, r := range s.recs[gate] {
		fps = append(fps, r.Fingerprint)
	}
	return fps
}

// upErr is an upstream's error that the test classifier reads as its Answer.
type upErr struct {
	msg string
	a   callgate.Answer
	err error
}

func (e *upErr) Error() string { return e.msg }

func (e *upErr) Unwrap() error { return e.err }

// classify answers an *upErr's Answer and OK for any other error.
func classify(err error) callgate.Answer {
	if e, ok := errors.AsType[*upErr](err); ok {
		return e.a
	}
	return callgate.Answer{Kind: callgate.OK}
}

func answer(a callgate.Answer) error { return &upErr{msg: "upstream answered", a: a} }

func refused() error {
	return &upErr{msg: "401 Unauthorized", a: callgate.Answer{Kind: callgate.Refused, Status: http.StatusUnauthorized}}
}

// third is a call that is refused after b's credential was refused twice, so it switches it off.
func third(b *callgate.Binding) func(context.Context) error {
	callgate.LastTry(b)
	return returns(refused())
}

// refuseThird switches credential off.
func refuseThird(t *testing.T, g *callgate.Gate, credential string) {
	t.Helper()
	b := g.Bind(t.Context(), secret(credential))
	if err := b.Call(t.Context(), callgate.Person, third(b)); err == nil {
		t.Fatal("the third refusal gives no error")
	}
}

func limited(a callgate.Answer) error {
	a.Kind = callgate.Limited
	return &upErr{msg: "429 Too Many Requests", a: a}
}

func transient(c httpclient.Cause) error {
	return &upErr{msg: "unreachable", a: callgate.Answer{Kind: callgate.Transient, Cause: c}}
}

func okErr(status int) error {
	return &upErr{msg: "refused this request", a: callgate.Answer{Kind: callgate.OK, Status: status}}
}

func returns(err error) func(context.Context) error {
	return func(context.Context) error { return err }
}

func secret(s string) masked.Secret { return masked.NewSecret(s) }

// config is a gate's Config over st, edited by each mod.
func config(st *store, mods ...func(*callgate.Config)) callgate.Config {
	cfg := callgate.Config{Service: service, Destinations: destinations("http://upstream.test/"), Classify: classify, Disables: st}
	for _, m := range mods {
		m(&cfg)
	}
	return cfg
}

// destinations is entries parsed, every one of them a valid fixture.
func destinations(entries ...string) callgate.Destinations {
	d, refused := callgate.ParseDestinations(entries)
	if refused != nil {
		panic(fmt.Sprintf("fixture destinations %q refused at %v", entries, refused))
	}
	return d
}

func newGate(t *testing.T, st *store, mods ...func(*callgate.Config)) *callgate.Gate {
	t.Helper()
	g, err := callgate.New(config(st, mods...))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if g == nil {
		t.Fatal("New returned a nil gate and no error")
	}
	return g
}

// inBubble runs fn as subtest name in its own synctest bubble.
func inBubble(t *testing.T, name string, fn func(t *testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) { synctest.Test(t, fn) })
}

// ran reports whether a call of class c reached its fn.
func ran(t *testing.T, b *callgate.Binding, c callgate.Class) (bool, error) {
	t.Helper()
	called := false
	err := b.Call(t.Context(), c, func(context.Context) error { called = true; return nil })
	return called, err
}

// refusal fails t unless err is the gate's refusal with code, and returns it.
func refusal(t *testing.T, err error, code errcode.Code) *callgate.RefusedError {
	t.Helper()
	re, ok := errors.AsType[*callgate.RefusedError](err)
	if !ok {
		t.Fatalf("err = %v, want a *callgate.RefusedError %s", err, code)
	}
	if re.Code != code {
		t.Errorf("refusal code = %q, want %q", re.Code, code)
	}
	if re.Service != service {
		t.Errorf("refusal service = %q, want %q", re.Service, service)
	}
	return re
}

// refusedUntil fails t unless err is code's refusal ending at until.
func refusedUntil(t *testing.T, err error, code errcode.Code, until time.Time) {
	t.Helper()
	if re := refusal(t, err, code); !re.Until.Equal(until) {
		t.Errorf("%s Until = %v, want %v", code, re.Until, until)
	}
}

// waitOf returns how long code's refusal waits from now.
func waitOf(t *testing.T, err error, code errcode.Code) time.Duration {
	t.Helper()
	return time.Until(refusal(t, err, code).Until)
}

// disable refuses b's credential three times, waiting out each wait.
func disable(t *testing.T, b *callgate.Binding) {
	t.Helper()
	for _, wait := range []time.Duration{5 * time.Minute, 30 * time.Minute, 0} {
		if err := b.Call(t.Context(), callgate.Background, returns(refused())); err == nil {
			t.Fatal("a Refused answer returned nil")
		}
		time.Sleep(wait)
	}
}

// cool sends five transient failures as Person calls, which starts a
// cooldown for Background calls.
func cool(t *testing.T, b *callgate.Binding) {
	t.Helper()
	for range 5 {
		_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
	}
}

// upstream is a fake transport that answers 200 after took, recording the
// pool of every attempt it was sent.
type upstream struct {
	sent []string
	took time.Duration
	mu   sync.Mutex
}

func (u *upstream) RoundTrip(r *http.Request) (*http.Response, error) {
	u.mu.Lock()
	u.sent = append(u.sent, r.Header.Get("X-Pool"))
	took := u.took
	u.mu.Unlock()
	if took > 0 {
		time.Sleep(took)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
}

func (u *upstream) sends() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.sent...)
}

func poolOf(r *http.Request) string { return r.Header.Get("X-Pool") }

// writeOf reads an attempt's write fact from its X-Write header.
func writeOf(r *http.Request) (write, known bool) {
	switch r.Header.Get("X-Write") {
	case "write":
		return true, true
	case "read":
		return false, true
	}
	return false, false
}

// writesBy is a Config mod telling writes by writeOf.
func writesBy(c *callgate.Config) { c.WriteOf = writeOf }

// attempt sends one GET on pool through rt, reads its body to the end, and
// answers then, or the transport's own error.
func attempt(rt http.RoundTripper, pool string, then error) func(context.Context) error {
	return func(ctx context.Context) error {
		return send(ctx, rt, http.MethodGet, pool, then)
	}
}

func send(ctx context.Context, rt http.RoundTripper, method, pool string, then error) error {
	return sendAs(ctx, rt, method, pool, "", then)
}

// sendAs is send with the attempt's X-Write header set to fact, which
// writeOf reads: "write", "read", or "" for no answer.
func sendAs(ctx context.Context, rt http.RoundTripper, method, pool, fact string, then error) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://upstream.test/", http.NoBody)
	if err != nil {
		return err
	}
	req.Header.Set("X-Pool", pool)
	if fact != "" {
		req.Header.Set("X-Write", fact)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return then
}

// logTo returns a Config mod logging into buf, and buf.
func logTo() (func(*callgate.Config), *syncBuffer) {
	buf := &syncBuffer{}
	return func(c *callgate.Config) {
		c.Logger = slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}, buf
}

type syncBuffer struct {
	b  bytes.Buffer
	mu sync.Mutex
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// writeStore is an in-memory WriteStore; addErr, countErr and pruneErr fail
// AddWrite, CountSince and PruneBefore while set.
type writeStore struct {
	addErr   error
	countErr error
	pruneErr error
	at       []time.Time
	mu       sync.Mutex
}

// fail sets the store's faults; nil clears one.
func (w *writeStore) fail(add, count, prune error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.addErr, w.countErr, w.pruneErr = add, count, prune
}

var _ callgate.WriteStore = (*writeStore)(nil)

func (w *writeStore) CountSince(_ context.Context, since time.Time) (int, time.Time, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.countErr != nil {
		return 0, time.Time{}, w.countErr
	}
	n, oldest := 0, time.Time{}
	for _, at := range w.at {
		if at.Before(since) {
			continue
		}
		if n == 0 || at.Before(oldest) {
			oldest = at
		}
		n++
	}
	return n, oldest, nil
}

func (w *writeStore) AddWrite(_ context.Context, at time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.addErr != nil {
		return w.addErr
	}
	w.at = append(w.at, at)
	return nil
}

func (w *writeStore) PruneBefore(_ context.Context, before time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pruneErr != nil {
		return w.pruneErr
	}
	kept := w.at[:0]
	for _, at := range w.at {
		if !at.Before(before) {
			kept = append(kept, at)
		}
	}
	w.at = kept
	return nil
}

func (w *writeStore) writes() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]time.Time(nil), w.at...)
}

// slowBody answers headers at once and takes took to deliver its body.
type slowBody struct{ took time.Duration }

func (s *slowBody) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: &sleepyReader{took: s.took}, Request: r}, nil
}

type sleepyReader struct {
	took time.Duration
	done bool
}

func (s *sleepyReader) Read(p []byte) (int, error) {
	if s.done {
		return 0, io.EOF
	}
	time.Sleep(s.took)
	s.done = true
	return copy(p, "ok"), nil
}

func (*sleepyReader) Close() error { return nil }

// sameState reports whether two states read alike, pool by pool.
func sameState(a, b callgate.State) bool {
	return a.Health == b.Health && a.Code == b.Code && a.Reason == b.Reason && a.Disable == b.Disable && a.Status == b.Status && a.Group == b.Group && a.Until.Equal(b.Until) &&
		slices.EqualFunc(a.Pools, b.Pools, func(p, q callgate.PoolState) bool {
			return p.Name == q.Name && p.Health == q.Health && p.Code == q.Code && p.Reason == q.Reason && p.Group == q.Group &&
				p.Until.Equal(q.Until) && p.Reset.Equal(q.Reset) && p.Remaining == q.Remaining && p.Limit == q.Limit && p.Reported == q.Reported
		})
}
