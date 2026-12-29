package toasttest

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

const appOrigin = "https://app.example.com"

// newDevice answers a browser's push subscription on FCM with fresh keys.
func newDevice(t *testing.T, n int) toast.Subscription {
	t.Helper()
	return toast.Subscription{Endpoint: fmt.Sprintf("https://fcm.googleapis.com/fcm/send/device-%d", n), P256dh: newPoint(t), Auth: newAuth(t)}
}

func newPoint(t *testing.T) string {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes())
}

func newAuth(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("rand: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func subscribeReq(sub toast.Subscription) toast.SubscribeRequest {
	return toast.SubscribeRequest{Subscription: sub, Lang: "en", Origin: appOrigin}
}

// session answers a session principal of account with its own session id.
func session(account, id string) toast.Principal {
	p := testdata.Session(account)
	p.Session, p.Device = id, "Safari on macOS"
	return p
}

// newGrantRig is a ready rig at head 5.
func newGrantRig(t *testing.T, opts ...HarnessOption) *rig {
	t.Helper()
	r := newRig(t, opts...)
	r.svc.MarkReady()
	r.h.SetHead(5)
	r.update(func(tx *store.Tx) error { return tx.PutCursor(store.Cursor{Seq: 5}) })
	return r
}

func (r *rig) subscribe(p toast.Principal, req toast.SubscribeRequest) toast.Created {
	r.t.Helper()
	c, err := r.svc.Subscribe(r.t.Context(), p, req)
	if err != nil {
		r.t.Fatalf("Subscribe: %v", err)
	}
	return c
}

func (r *rig) proof(c toast.Created) *toast.Proof {
	r.t.Helper()
	p, err := toast.ParseProof(c.Proof)
	if err != nil {
		r.t.Fatalf("ParseProof of a created proof: %v", err)
	}
	return &p
}

func (r *rig) subscription(id string) (store.Subscription, bool) {
	r.t.Helper()
	var (
		row   store.Subscription
		found bool
	)
	if err := r.look(func(tx *store.Tx) error {
		var err error
		row, found, err = tx.Subscription(id)
		return err
	}); err != nil {
		r.t.Fatalf("Subscription: %v", err)
	}
	return row, found
}

func (r *rig) installation(id string) (store.Installation, bool) {
	r.t.Helper()
	var (
		row   store.Installation
		found bool
	)
	if err := r.look(func(tx *store.Tx) error {
		var err error
		row, found, err = tx.Installation(id)
		return err
	}); err != nil {
		r.t.Fatalf("Installation: %v", err)
	}
	return row, found
}

func (r *rig) subscriptionCount() int64 {
	r.t.Helper()
	var n int64
	if err := r.look(func(tx *store.Tx) error {
		var err error
		n, err = tx.SubscriptionCount()
		return err
	}); err != nil {
		r.t.Fatalf("SubscriptionCount: %v", err)
	}
	return n
}

// wantFields fails unless err is an errcode.FieldErrors of exactly want,
// each passing Field.Valid.
func wantFields(t *testing.T, err error, want ...errcode.Field) {
	t.Helper()
	fs, ok := errors.AsType[errcode.FieldErrors](err)
	if !ok {
		t.Fatalf("error = %v, want errcode.FieldErrors %+v", err, want)
	}
	if len(fs) != len(want) {
		t.Fatalf("fields = %+v, want %+v", fs, want)
	}
	for i := range fs {
		if fs[i].Path != want[i].Path || fs[i].Code != want[i].Code {
			t.Errorf("field %d = %+v, want %+v", i, fs[i], want[i])
		}
		if !fs[i].Valid() {
			t.Errorf("field %+v fails errcode.Field.Valid", fs[i])
		}
	}
}

var (
	endpointMalformed = errcode.Field{Path: "endpoint", Code: errcode.FieldMalformed}
	keysMalformed     = errcode.Field{Path: "keys", Code: errcode.FieldMalformed}
)

// noProofLogged fails if any captured line holds the proof or its secret.
func (r *rig) noProofLogged(proof string) {
	r.t.Helper()
	secret := proof[strings.IndexByte(proof, '.')+1:]
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	for _, line := range *r.log.lines {
		for k, v := range line.attrs {
			if strings.Contains(v, secret) {
				r.t.Errorf("log line %s holds the proof in %s", line.msg, k)
			}
		}
	}
}

func TestSubscribe(t *testing.T) {
	t.Run("a press makes a new installation and answers the proof once", func(t *testing.T) { testPress(t) })
	t.Run("an exact repeat of a lost press moves the row to a new installation", func(t *testing.T) {
		r := newGrantRig(t)
		dev := newDevice(t, 1)
		first := r.subscribe(testdata.Session(alice), subscribeReq(dev))
		r.advance(time.Minute)
		again := r.subscribe(testdata.Session(alice), subscribeReq(dev))
		if again.ID != first.ID || again.Installation == first.Installation || again.Binding == first.Binding || again.Proof == first.Proof {
			t.Errorf("the repeat answered %+v after %+v, want the same row under a new installation, binding and proof", again, first)
		}
		if row, _ := r.subscription(first.ID); row.Installation != again.Installation {
			t.Errorf("the row is under %s, want %s", row.Installation, again.Installation)
		}
		if old, _ := r.installation(first.Installation); !old.EndedAt.Equal(r.clock.Now()) {
			t.Errorf("the old installation's ended_at = %v, want now", old.EndedAt)
		}
		if n := r.subscriptionCount(); n != 1 {
			t.Errorf("SubscriptionCount = %d, want 1", n)
		}
	})
	t.Run("the 21st live grant answers ErrLimit and evicts nothing, and an ended grant holds no slot", func(t *testing.T) {
		testCap(t)
	})
	t.Run("a repeat that revives an ended grant takes a slot", func(t *testing.T) {
		r := newGrantRig(t)
		ended := newDevice(t, 0)
		r.subscribe(session(alice, "x"), subscribeReq(ended))
		for i := 1; i < 20; i++ {
			if i == 10 {
				r.advance(time.Hour)
			}
			r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, i)))
		}
		r.endGrants(toast.End{Account: alice, Seq: 6, Sessions: []string{"x"}})
		r.advance(time.Hour)
		r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 20)))
		if _, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(ended)); !errors.Is(err, toast.ErrLimit) {
			t.Errorf("reviving an ended grant at 20 live = %v, want ErrLimit", err)
		}
	})
	t.Run("an end in the log from before the subscribe does not end the new grant", func(t *testing.T) {
		r := newGrantRig(t)
		r.h.SetHead(6) // the end of every sign-in, not read by the follower yet
		var c toast.Created
		_, moved, err := r.rebindAsync(func() (toast.Rebound, error) {
			var err error
			c, err = r.svc.Subscribe(t.Context(), session(alice, "session-new"), subscribeReq(newDevice(t, 1)))
			return toast.Rebound{}, err
		}, func(moved time.Duration) {
			if moved == time.Second {
				r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
					return errors.Join(s.EndGrants(ctx, tx, toast.End{Account: alice, Seq: 6, AccountWide: true}), s.Advance(ctx, tx, toast.Cursor{Seq: 6}))
				})
			}
		})
		if err != nil || moved < time.Second {
			t.Fatalf("Subscribe = %v after %v, want it to wait for the follower", err, moved)
		}
		if row, _ := r.subscription(c.ID); row.EndSeq != 0 || row.CreatedSeq != 6 {
			t.Errorf("the new grant = ended by %d, created at %d; want live since 6", row.EndSeq, row.CreatedSeq)
		}
	})
	t.Run("a subscribe that only waited for the log uses up none of the ten an hour", func(t *testing.T) {
		r := newGrantRig(t)
		r.h.SetHead(6)
		press := func(n int) error {
			_, _, err := r.rebindAsync(func() (toast.Rebound, error) {
				_, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(newDevice(t, n)))
				return toast.Rebound{}, err
			}, nil)
			return err
		}
		for n := range 10 {
			if err := press(n); !errors.Is(err, toast.ErrStarting) {
				t.Fatalf("Subscribe behind the log = %v, want ErrStarting", err)
			}
		}
		r.update(func(tx *store.Tx) error { return tx.PutCursor(store.Cursor{Seq: 6}) })
		if err := press(10); err != nil {
			t.Errorf("Subscribe once the log is read = %v, want it to work", err)
		}
	})
	t.Run("an endpoint another account holds is refused and its grant and deliveries stay", func(t *testing.T) {
		testEndpointConflict(t)
	})
	t.Run("a subscription the check refuses writes nothing", func(t *testing.T) {
		r := newGrantRig(t)
		off := newDevice(t, 1)
		off.Endpoint = "https://push.example.com/send/1"
		if _, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(off)); !errors.Is(err, toast.ErrPushHost) {
			t.Errorf("a host off the list = %v, want ErrPushHost", err)
		}
		for name, sub := range map[string]toast.Subscription{
			"plain http":      {Endpoint: "http://fcm.googleapis.com/fcm/send/1", P256dh: newPoint(t), Auth: newAuth(t)},
			"a port":          {Endpoint: "https://fcm.googleapis.com:443/fcm/send/1", P256dh: newPoint(t), Auth: newAuth(t)},
			"a fragment":      {Endpoint: "https://fcm.googleapis.com/fcm/send/1#x", P256dh: newPoint(t), Auth: newAuth(t)},
			"over 1024 bytes": {Endpoint: "https://fcm.googleapis.com/" + strings.Repeat("a", 1000), P256dh: newPoint(t), Auth: newAuth(t)},
		} {
			_, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(sub))
			t.Run(name, func(t *testing.T) { wantFields(t, err, endpointMalformed) })
		}
		bad := newDevice(t, 2)
		bad.Auth = base64.RawURLEncoding.EncodeToString(make([]byte, 15))
		_, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(bad))
		wantFields(t, err, keysMalformed)
		bad.Auth, bad.P256dh = newAuth(t), base64.RawURLEncoding.EncodeToString(make([]byte, 65))
		_, err = r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(bad))
		wantFields(t, err, keysMalformed)
		if n := r.subscriptionCount(); n != 0 {
			t.Errorf("SubscriptionCount = %d, want 0", n)
		}
	})
	t.Run("an Origin over 267 bytes is refused", func(t *testing.T) {
		r := newGrantRig(t)
		req := subscribeReq(newDevice(t, 1))
		req.Origin = "https://" + strings.Repeat("a", 259)
		if _, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), req); err != nil {
			t.Errorf("a 267-byte origin = %v, want accepted", err)
		}
		req = subscribeReq(newDevice(t, 2))
		req.Origin = "https://" + strings.Repeat("a", 260)
		_, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), req)
		wantFields(t, err, errcode.Field{Path: "origin", Code: errcode.FieldRange})
		if fs, _ := errors.AsType[errcode.FieldErrors](err); len(fs) == 1 && (fs[0].Range == nil || *fs[0].Range.Max != 267 || fs[0].Range.Of != errcode.RangeBytes) {
			t.Errorf("the origin's range = %+v, want at most 267 bytes", fs[0].Range)
		}
	})
	t.Run("lang and tz are checked", func(t *testing.T) {
		r := newGrantRig(t)
		for name, c := range map[string]struct {
			req  func(*toast.SubscribeRequest)
			want errcode.Field
		}{
			"no lang":        {func(q *toast.SubscribeRequest) { q.Lang = "" }, errcode.Field{Path: "lang", Code: errcode.FieldRequired}},
			"a bad lang":     {func(q *toast.SubscribeRequest) { q.Lang = "not a tag" }, errcode.Field{Path: "lang", Code: errcode.FieldMalformed}},
			"a 36-byte lang": {func(q *toast.SubscribeRequest) { q.Lang = "en-x-aaaaaaaa-bbbbbbbb-cccccccc-dddd" }, errcode.Field{Path: "lang", Code: errcode.FieldMalformed}},
			"a bad zone":     {func(q *toast.SubscribeRequest) { q.TZ = "Mars/Base" }, errcode.Field{Path: "tz", Code: errcode.FieldMalformed}},
		} {
			t.Run(name, func(t *testing.T) {
				req := subscribeReq(newDevice(t, 1))
				c.req(&req)
				_, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), req)
				wantFields(t, err, c.want)
			})
		}
	})
	t.Run("a 35-byte lang is accepted", func(t *testing.T) {
		r := newGrantRig(t)
		req := subscribeReq(newDevice(t, 1))
		req.Lang = "en-x-aaaaaaaa-bbbbbbbb-cccccccc-ddd"
		if _, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), req); err != nil {
			t.Errorf("Subscribe with a 35-byte tag = %v, want accepted", err)
		}
	})
	t.Run("past 10 subscribes an hour across Subscribe and Resubscribe answers RateLimitError", func(t *testing.T) {
		testSubscribeRate(t)
	})
	t.Run("before Ready answers ErrStarting", func(t *testing.T) {
		r := newRig(t)
		if _, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(newDevice(t, 1))); !errors.Is(err, toast.ErrStarting) {
			t.Errorf("Subscribe before Ready = %v, want ErrStarting", err)
		}
		if _, err := r.svc.Resubscribe(t.Context(), testdata.Session(alice), nil, subscribeReq(newDevice(t, 1))); !errors.Is(err, toast.ErrStarting) {
			t.Errorf("Resubscribe before Ready = %v, want ErrStarting", err)
		}
		if _, err := r.svc.Rebind(t.Context(), testdata.Session(alice), nil, "id", toast.RebindRequest{Lang: "en"}); !errors.Is(err, toast.ErrStarting) {
			t.Errorf("Rebind before Ready = %v, want ErrStarting", err)
		}
	})
	t.Run("a head that cannot be read answers ErrStarting with its error", func(t *testing.T) {
		unreadable := errors.New("log unreadable")
		r := newGrantRig(t, WithConfig(func(cfg *toast.Config) {
			cfg.Head = func(context.Context, *sqlitestore.Tx) (uint64, error) { return 0, unreadable }
		}))
		_, _, err := r.rebindAsync(func() (toast.Rebound, error) {
			_, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(newDevice(t, 1)))
			return toast.Rebound{}, err
		}, func(time.Duration) {})
		if !errors.Is(err, toast.ErrStarting) || !errors.Is(err, unreadable) {
			t.Errorf("Subscribe with no head = %v, want ErrStarting wrapping the head's error", err)
		}
	})
	t.Run("tz seeds a preference row with none and leaves a set one", func(t *testing.T) {
		r := newGrantRig(t)
		req := subscribeReq(newDevice(t, 1))
		req.TZ = "Europe/Paris"
		r.subscribe(testdata.Session(alice), req)
		p, err := r.svc.Preferences(t.Context(), testdata.Session(alice))
		if err != nil || p.TZ != "Europe/Paris" || p.Preset != testdata.Table().Default {
			t.Errorf("Preferences = %+v, %v; want the default preset in Europe/Paris", p, err)
		}
		req = subscribeReq(newDevice(t, 2))
		req.TZ = "Asia/Tokyo"
		r.subscribe(testdata.Session(alice), req)
		if p, _ := r.svc.Preferences(t.Context(), testdata.Session(alice)); p.TZ != "Europe/Paris" {
			t.Errorf("a second subscribe moved the zone to %s", p.TZ)
		}
	})
	t.Run("private is true unless the body says false", func(t *testing.T) {
		r := newGrantRig(t)
		shown := false
		req := subscribeReq(newDevice(t, 1))
		req.Private = &shown
		c1 := r.subscribe(testdata.Session(alice), req)
		c2 := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
		if row, _ := r.subscription(c1.ID); row.Private {
			t.Error("private false was stored true")
		}
		if row, _ := r.subscription(c2.ID); !row.Private {
			t.Error("an absent private was stored false")
		}
	})
}

func testPress(t *testing.T) {
	r := newGrantRig(t)
	r.readyAt(7)
	req := subscribeReq(newDevice(t, 1))
	c := r.subscribe(testdata.Session(alice), req)
	proof := r.proof(c)
	if proof.Installation != c.Installation || len(c.Installation) != 32 || strings.Trim(c.Installation, "0123456789abcdef") != "" {
		t.Errorf("installation %q, proof's %q; want one 32-hex id", c.Installation, proof.Installation)
	}
	if len(c.ID) != 22 || len(c.Binding) != 22 || c.ID == c.Binding {
		t.Errorf("id %q, binding %q; want two 16-byte base64url ids", c.ID, c.Binding)
	}
	inst, found := r.installation(c.Installation)
	if !found || inst.Account != alice || inst.Epoch != "" || inst.ProofHash == ([32]byte{}) || inst.ProofHash == proof.Secret {
		t.Errorf("installation = %+v (found %v), want alice's with the proof's hash only", inst, found)
	}
	row, _ := r.subscription(c.ID)
	key, _ := serverKey(t, r.db)
	if got := keysOf(t, row); got != store.Keys(req.Subscription) {
		t.Errorf("the stored keys = %+v, want the request's", got)
	}
	want := row
	want.RenewedAt, want.CreatedAt, want.ID, want.Account = serviceStart, serviceStart, c.ID, alice
	want.Installation, want.PushHost, want.Origin, want.Lang, want.Binding = c.Installation, "fcm.googleapis.com", appOrigin, "en", c.Binding
	want.RenewedBy, want.Device, want.KeyID, want.CreatedSeq, want.Private = "session-alice", "Firefox on Linux", key.KeyID, 7, true
	want.ExpiresAt, want.EndSeq = time.Time{}, 0
	if !same(row, want) {
		t.Errorf("subscription = %+v, want %+v", row, want)
	}
	if got, err := r.svc.VerifyProof(t.Context(), alice, c.Proof); err != nil || got != c.Installation {
		t.Errorf("VerifyProof of the created proof = %q, %v; want the installation", got, err)
	}
	r.noProofLogged(c.Proof)
}

func testCap(t *testing.T) {
	r := newGrantRig(t)
	var first toast.Created
	for i := range 20 {
		if i > 0 && i%10 == 0 {
			r.advance(time.Hour)
		}
		c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, i)))
		if i == 0 {
			first = c
		}
	}
	r.advance(time.Hour)
	if _, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(newDevice(t, 20))); !errors.Is(err, toast.ErrLimit) {
		t.Errorf("the 21st = %v, want ErrLimit", err)
	}
	if n := r.subscriptionCount(); n != 20 {
		t.Errorf("SubscriptionCount = %d, want 20 with nothing evicted", n)
	}
	if _, err := r.svc.Subscribe(t.Context(), testdata.Session(bob), subscribeReq(newDevice(t, 21))); err != nil {
		t.Errorf("another account's first = %v, want accepted", err)
	}
	r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
		return s.EndGrants(ctx, tx, toast.End{Account: alice, Seq: 9, Sessions: []string{"session-alice"}})
	})
	if _, err := r.svc.Subscribe(t.Context(), session(alice, "session-2"), subscribeReq(newDevice(t, 22))); err != nil {
		t.Errorf("a subscribe after the grants ended = %v, want accepted", err)
	}
	if row, _ := r.subscription(first.ID); row.EndSeq != 9 {
		t.Errorf("an ended grant's row = %+v, want kept with end_seq 9", row)
	}
}

func testEndpointConflict(t *testing.T) {
	r := newGrantRig(t)
	dev := newDevice(t, 1)
	held := r.subscribe(testdata.Session(alice), subscribeReq(dev))
	r.update(func(tx *store.Tx) error {
		return owes(tx, alice, held.ID)
	})
	before, _ := r.subscription(held.ID)
	_, err := r.svc.Subscribe(t.Context(), testdata.Session(bob), subscribeReq(dev))
	wantFields(t, err, endpointMalformed)
	if strings.Contains(err.Error(), alice) {
		t.Errorf("the refusal %q names the account that holds the endpoint", err)
	}
	if after, _ := r.subscription(held.ID); !same(after, before) {
		t.Errorf("alice's grant = %+v, want %+v untouched", after, before)
	}
	if ds := r.deliveries(toast1); len(ds) != 1 || ds[0].State != store.DeliveryPending {
		t.Errorf("alice's deliveries = %+v, want the pending one kept", ds)
	}
	if res, err := r.svc.Resubscribe(t.Context(), testdata.Session(bob), r.proof(held), subscribeReq(dev)); err != nil || res.Outcome != toast.Unknown {
		t.Errorf("bob presenting alice's proof = %+v, %v; want Unknown", res, err)
	}
	r.advance(59 * time.Minute)
	_, err = r.svc.Subscribe(t.Context(), testdata.Session(bob), subscribeReq(dev))
	wantFields(t, err, endpointMalformed)
	lines := r.log.named("toast.endpoint.conflict")
	if len(lines) != 1 || lines[0].attrs["account_id"] != bob || lines[0].level != slog.LevelInfo {
		t.Errorf("toast.endpoint.conflict lines = %+v, want one info for bob within the hour", lines)
	}
	r.advance(time.Minute)
	_, _ = r.svc.Subscribe(t.Context(), testdata.Session(bob), subscribeReq(dev))
	if lines := r.log.named("toast.endpoint.conflict"); len(lines) != 2 {
		t.Errorf("conflict lines after an hour = %d, want 2", len(lines))
	}
	r.noProofLogged(held.Proof)
}

func testSubscribeRate(t *testing.T) {
	r := newGrantRig(t)
	c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 0)))
	for i := 1; i < 9; i++ {
		r.advance(time.Minute)
		r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, i)))
	}
	if _, err := r.svc.Resubscribe(t.Context(), testdata.Session(alice), r.proof(c), subscribeReq(newDevice(t, 9))); err != nil {
		t.Fatalf("the 10th, a resubscribe = %v, want accepted", err)
	}
	_, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(newDevice(t, 10)))
	rl, ok := errors.AsType[*toast.RateLimitError](err)
	if !ok || rl.RetryAfter != 52*time.Minute {
		t.Fatalf("the 11th = %v, want *RateLimitError retrying after the first leaves the hour, 52 min", err)
	}
	if _, err := r.svc.Resubscribe(t.Context(), testdata.Session(alice), r.proof(c), subscribeReq(newDevice(t, 10))); !errors.As(err, &rl) {
		t.Errorf("an 11th resubscribe = %v, want *RateLimitError", err)
	}
	if _, err := r.svc.Subscribe(t.Context(), testdata.Session(bob), subscribeReq(newDevice(t, 11))); err != nil {
		t.Errorf("another account = %v, want its own rate", err)
	}
	r.advance(52 * time.Minute)
	if _, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(newDevice(t, 12))); err != nil {
		t.Errorf("after the first left the hour = %v, want accepted", err)
	}
}

func TestSubscriptionExpiry(t *testing.T) {
	r := newGrantRig(t)
	none := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
	if row, _ := r.subscription(none.ID); !row.ExpiresAt.IsZero() {
		t.Errorf("a null expirationTime stored %v, want none", row.ExpiresAt)
	}
	req := subscribeReq(newDevice(t, 2))
	req.Expires = serviceStart.Add(48 * time.Hour)
	dated := r.subscribe(testdata.Session(alice), req)
	if row, _ := r.subscription(dated.ID); !row.ExpiresAt.Equal(req.Expires) {
		t.Errorf("ExpiresAt = %v, want %v", row.ExpiresAt, req.Expires)
	}
	refresh := subscribeReq(newDevice(t, 3))
	refresh.Expires = serviceStart.Add(96 * time.Hour)
	refresh.Replaces = &toast.Binding{ID: dated.ID, Binding: dated.Binding}
	res, err := r.svc.Resubscribe(t.Context(), testdata.Session(alice), r.proof(dated), refresh)
	if err != nil || res.Outcome != toast.Written {
		t.Fatalf("the refresh = %+v, %v; want Written", res, err)
	}
	if row, _ := r.subscription(res.Binding.ID); !row.ExpiresAt.Equal(refresh.Expires) {
		t.Errorf("the refresh's ExpiresAt = %v, want %v", row.ExpiresAt, refresh.Expires)
	}
}

func TestResubscribe(t *testing.T) {
	t.Run("a missing, wrong or another account's proof answers Unknown and writes nothing", func(t *testing.T) {
		r := newGrantRig(t)
		c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		wrong := *r.proof(c)
		wrong.Secret[0] ^= 1
		for name, call := range map[string]func() (toast.Resubscribed, error){
			"missing": func() (toast.Resubscribed, error) {
				return r.svc.Resubscribe(t.Context(), testdata.Session(alice), nil, subscribeReq(newDevice(t, 2)))
			},
			"wrong": func() (toast.Resubscribed, error) {
				return r.svc.Resubscribe(t.Context(), testdata.Session(alice), &wrong, subscribeReq(newDevice(t, 2)))
			},
			"another account's": func() (toast.Resubscribed, error) {
				return r.svc.Resubscribe(t.Context(), testdata.Session(bob), r.proof(c), subscribeReq(newDevice(t, 2)))
			},
		} {
			t.Run(name, func(t *testing.T) {
				if res, err := call(); err != nil || res.Outcome != toast.Unknown {
					t.Errorf("Resubscribe = %+v, %v; want Unknown", res, err)
				}
			})
		}
		if n := r.subscriptionCount(); n != 1 {
			t.Errorf("SubscriptionCount = %d, want 1", n)
		}
	})
	t.Run("another epoch's proof answers Unknown and its installation is deleted", func(t *testing.T) {
		r := newGrantRig(t)
		c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
			return s.Advance(ctx, tx, toast.Cursor{Seq: 5, Epoch: "epoch-2"})
		})
		if res, err := r.svc.Resubscribe(t.Context(), testdata.Session(alice), r.proof(c), subscribeReq(newDevice(t, 1))); err != nil || res.Outcome != toast.Unknown {
			t.Errorf("Resubscribe = %+v, %v; want Unknown", res, err)
		}
		if _, found := r.installation(c.Installation); found {
			t.Error("the other epoch's installation was kept")
		}
	})
	t.Run("a stopped proof answers Stopped and writes nothing, and a press after it makes a new installation", func(t *testing.T) {
		r := newGrantRig(t)
		here := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		dev := newDevice(t, 2)
		there := r.subscribe(testdata.Session(alice), subscribeReq(dev))
		if err := r.svc.Stop(t.Context(), testdata.Session(alice), r.proof(here), there.ID, func(context.Context) error { return nil }); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		res, err := r.svc.Resubscribe(t.Context(), testdata.Session(alice), r.proof(there), subscribeReq(dev))
		if err != nil || res.Outcome != toast.Stopped {
			t.Errorf("Resubscribe with the stopped proof = %+v, %v; want Stopped", res, err)
		}
		if n := r.subscriptionCount(); n != 1 {
			t.Errorf("SubscriptionCount = %d, want 1", n)
		}
		again := r.subscribe(testdata.Session(alice), subscribeReq(dev))
		if again.Installation == there.Installation {
			t.Error("a press after the stop joined the stopped installation")
		}
	})
	t.Run("an exact repeat answers the stored row", func(t *testing.T) {
		r := newGrantRig(t)
		dev := newDevice(t, 1)
		c := r.subscribe(testdata.Session(alice), subscribeReq(dev))
		res, err := r.svc.Resubscribe(t.Context(), testdata.Session(alice), r.proof(c), subscribeReq(dev))
		if err != nil || res.Outcome != toast.Repeat || res.Binding != (toast.Binding{ID: c.ID, Binding: c.Binding}) {
			t.Errorf("the repeat = %+v, %v; want Repeat with the stored binding", res, err)
		}
	})
	t.Run("an exact repeat under another installation of the account moves the row to the proven one", func(t *testing.T) {
		r := newGrantRig(t)
		dev := newDevice(t, 1)
		first := r.subscribe(testdata.Session(alice), subscribeReq(dev))
		second := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
		res, err := r.svc.Resubscribe(t.Context(), testdata.Session(alice), r.proof(second), subscribeReq(dev))
		if err != nil || res.Outcome != toast.Written || res.Binding.ID != first.ID {
			t.Fatalf("Resubscribe = %+v, %v; want the row Written in place", res, err)
		}
		if row, _ := r.subscription(first.ID); row.Installation != second.Installation {
			t.Errorf("the row is under %s, want the proven %s", row.Installation, second.Installation)
		}
		if inst, _ := r.installation(first.Installation); !inst.EndedAt.Equal(r.clock.Now()) {
			t.Error("the installation the row left has no ended_at")
		}
	})
	t.Run("a refresh with replaces and the proof replaces in one transaction, even at the cap", func(t *testing.T) {
		testRefresh(t)
	})
	t.Run("replaces naming a subscription the proof does not hold is refused", func(t *testing.T) {
		r := newGrantRig(t)
		here := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		there := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
		for name, b := range map[string]toast.Binding{
			"another installation's": {ID: there.ID, Binding: there.Binding},
			"a wrong binding":        {ID: here.ID, Binding: there.Binding},
			"no such row":            {ID: "missing", Binding: here.Binding},
		} {
			req := subscribeReq(newDevice(t, 3))
			req.Replaces = &b
			_, err := r.svc.Resubscribe(t.Context(), testdata.Session(alice), r.proof(here), req)
			t.Run(name, func(t *testing.T) { wantFields(t, err, errcode.Field{Path: "replaces", Code: errcode.FieldUnknown}) })
		}
		if n := r.subscriptionCount(); n != 2 {
			t.Errorf("SubscriptionCount = %d, want 2", n)
		}
	})
	t.Run("a refresh replacing an ended grant takes a slot", func(t *testing.T) {
		r := newGrantRig(t)
		c := r.subscribe(session(alice, "x"), subscribeReq(newDevice(t, 0)))
		for i := 1; i < 20; i++ {
			if i == 10 {
				r.advance(time.Hour)
			}
			r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, i)))
		}
		r.endGrants(toast.End{Account: alice, Seq: 6, Sessions: []string{"x"}})
		r.advance(time.Hour)
		r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 20)))
		req := subscribeReq(newDevice(t, 99))
		req.Replaces = &toast.Binding{ID: c.ID, Binding: c.Binding}
		if _, err := r.svc.Resubscribe(t.Context(), session(alice, "y"), r.proof(c), req); !errors.Is(err, toast.ErrLimit) {
			t.Errorf("a refresh of an ended grant at 20 live = %v, want ErrLimit", err)
		}
	})
	t.Run("changed keys are refused unless the proof holds the row", func(t *testing.T) {
		r := newGrantRig(t)
		dev := newDevice(t, 1)
		c := r.subscribe(testdata.Session(alice), subscribeReq(dev))
		other := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
		before, _ := r.subscription(c.ID)
		rekeyed := dev
		rekeyed.P256dh, rekeyed.Auth = newPoint(t), newAuth(t)
		_, err := r.svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(rekeyed))
		wantFields(t, err, keysMalformed)
		_, err = r.svc.Resubscribe(t.Context(), testdata.Session(alice), r.proof(other), subscribeReq(rekeyed))
		wantFields(t, err, keysMalformed)
		if after, _ := r.subscription(c.ID); !same(after, before) {
			t.Errorf("the stored row = %+v, want %+v untouched", after, before)
		}
		res, err := r.svc.Resubscribe(t.Context(), testdata.Session(alice), r.proof(c), subscribeReq(rekeyed))
		if err != nil || res.Outcome != toast.Written || res.Binding.ID != c.ID {
			t.Errorf("the proven change = %+v, %v; want Written in place", res, err)
		}
		if row, _ := r.subscription(c.ID); keysOf(t, row) != store.Keys(rekeyed) {
			t.Error("the proven change kept the old keys")
		}
	})
	t.Run("a silent subscribe after the grant ended writes a live grant", func(t *testing.T) {
		r := newGrantRig(t)
		dev := newDevice(t, 1)
		c := r.subscribe(testdata.Session(alice), subscribeReq(dev))
		r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
			return s.EndGrants(ctx, tx, toast.End{Account: alice, Seq: 6, AccountWide: true})
		})
		if inst, _ := r.installation(c.Installation); inst.EndedAt.IsZero() {
			t.Error("the installation with no live grant has no ended_at")
		}
		r.readyAt(8)
		res, err := r.svc.Resubscribe(t.Context(), session(alice, "session-2"), r.proof(c), subscribeReq(dev))
		if err != nil || res.Outcome != toast.Written || res.Binding.ID != c.ID || res.Binding.Binding == c.Binding {
			t.Fatalf("Resubscribe = %+v, %v; want Written in place under a new binding", res, err)
		}
		row, _ := r.subscription(c.ID)
		if row.EndSeq != 0 || row.CreatedSeq != 8 || row.RenewedBy != "session-2" {
			t.Errorf("the row = %+v, want live, created at head 8, renewed by session-2", row)
		}
		if inst, _ := r.installation(c.Installation); !inst.EndedAt.IsZero() {
			t.Error("the installation a grant joined kept its ended_at")
		}
	})
}

func testRefresh(t *testing.T) {
	r := newGrantRig(t)
	c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 0)))
	for i := 1; i < 20; i++ {
		if i%9 == 0 {
			r.advance(time.Hour)
		}
		r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, i)))
	}
	r.advance(time.Hour)
	r.update(func(tx *store.Tx) error {
		return owes(tx, alice, c.ID)
	})
	req := subscribeReq(newDevice(t, 99))
	req.Replaces = &toast.Binding{ID: c.ID, Binding: c.Binding}
	res, err := r.svc.Resubscribe(t.Context(), testdata.Session(alice), r.proof(c), req)
	if err != nil || res.Outcome != toast.Written || res.Binding.ID == c.ID {
		t.Fatalf("the refresh = %+v, %v; want a new row Written", res, err)
	}
	if _, found := r.subscription(c.ID); found {
		t.Error("the replaced row is still stored")
	}
	if row, _ := r.subscription(res.Binding.ID); row.Installation != c.Installation || keysOf(t, row).Endpoint != req.Endpoint {
		t.Errorf("the new row = %+v, want under the proven installation", row)
	}
	if n := r.subscriptionCount(); n != 20 {
		t.Errorf("SubscriptionCount = %d, want 20", n)
	}
	if ds := r.deliveries(toast1); len(ds) != 0 {
		t.Errorf("deliveries to the replaced subscription = %+v, want none left", ds)
	}
}

// rebindAsync runs rebind on its own goroutine and, each time it waits on
// a timer, moves the clock 100 ms, calling step after each move with the
// time moved so far.
func (r *rig) rebindAsync(rebind func() (toast.Rebound, error), step func(moved time.Duration)) (toast.Rebound, time.Duration, error) {
	r.t.Helper()
	type answer struct {
		res toast.Rebound
		err error
	}
	done := make(chan answer, 1)
	go func() {
		res, err := rebind()
		done <- answer{res, err}
	}()
	moved := time.Duration(0)
	for {
		select {
		case a := <-done:
			return a.res, moved, a.err
		default:
		}
		if r.clock.m.Armed() == 0 {
			runtime.Gosched()
			continue
		}
		if moved > time.Minute {
			r.t.Fatal("the rebind did not answer within a minute of clock time")
		}
		r.clock.Advance(100 * time.Millisecond)
		moved += 100 * time.Millisecond
		if step != nil {
			step(moved)
		}
	}
}

func TestRebind(t *testing.T) {
	t.Run("a rebind renews the grant under the calling session", func(t *testing.T) {
		r := newGrantRig(t)
		c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		r.advance(time.Hour)
		res, err := r.svc.Rebind(t.Context(), session(alice, "session-2"), r.proof(c), c.ID, toast.RebindRequest{Lang: "fr"})
		if err != nil || res != (toast.Rebound{Outcome: toast.Renewed, Binding: c.Binding}) {
			t.Fatalf("Rebind = %+v, %v; want Renewed with the stored binding", res, err)
		}
		row, _ := r.subscription(c.ID)
		if row.RenewedBy != "session-2" || row.Device != "Safari on macOS" || !row.RenewedAt.Equal(r.clock.Now()) || row.Lang != "fr" || !row.Private {
			t.Errorf("the row = %+v, want renewed by session-2 now in fr, private kept", row)
		}
		shown := false
		if _, err := r.svc.Rebind(t.Context(), testdata.Session(alice), r.proof(c), c.ID, toast.RebindRequest{Lang: "en", Private: &shown}); err != nil {
			t.Fatalf("Rebind: %v", err)
		}
		if row, _ := r.subscription(c.ID); row.Private {
			t.Error("private false was not recorded")
		}
	})
	t.Run("without the proof, or with another installation's, renews nothing", func(t *testing.T) {
		r := newGrantRig(t)
		c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		other := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
		r.advance(time.Hour)
		before, _ := r.subscription(c.ID)
		if res, err := r.svc.Rebind(t.Context(), session(alice, "s2"), nil, c.ID, toast.RebindRequest{Lang: "fr"}); err != nil || res.Outcome != toast.Unknown {
			t.Errorf("Rebind with no proof = %+v, %v; want Unknown", res, err)
		}
		if _, err := r.svc.Rebind(t.Context(), session(alice, "s2"), r.proof(other), c.ID, toast.RebindRequest{Lang: "fr"}); !errors.Is(err, toast.ErrNotFound) {
			t.Errorf("Rebind with another installation's proof = %v, want ErrNotFound", err)
		}
		if res, err := r.svc.Rebind(t.Context(), session(bob, "s3"), r.proof(c), c.ID, toast.RebindRequest{Lang: "fr"}); err != nil || res.Outcome != toast.Unknown {
			t.Errorf("Rebind by another account = %+v, %v; want Unknown", res, err)
		}
		if after, _ := r.subscription(c.ID); !same(after, before) {
			t.Errorf("the row = %+v, want %+v untouched", after, before)
		}
	})
	t.Run("an ended grant answers ErrNotFound and a stopped installation Stopped", func(t *testing.T) {
		r := newGrantRig(t)
		c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		other := r.subscribe(session(alice, "session-2"), subscribeReq(newDevice(t, 2)))
		r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
			return s.EndGrants(ctx, tx, toast.End{Account: alice, Seq: 6, Sessions: []string{"session-alice"}})
		})
		r.h.SetHead(6)
		r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
			return s.Advance(ctx, tx, toast.Cursor{Seq: 6})
		})
		if _, err := r.svc.Rebind(t.Context(), testdata.Session(alice), r.proof(c), c.ID, toast.RebindRequest{Lang: "en"}); !errors.Is(err, toast.ErrNotFound) {
			t.Errorf("Rebind of an ended grant = %v, want ErrNotFound", err)
		}
		if err := r.svc.Stop(t.Context(), testdata.Session(alice), r.proof(c), other.ID, func(context.Context) error { return nil }); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if res, err := r.svc.Rebind(t.Context(), testdata.Session(alice), r.proof(other), other.ID, toast.RebindRequest{Lang: "en"}); err != nil || res.Outcome != toast.Stopped {
			t.Errorf("Rebind of a stopped installation = %+v, %v; want Stopped", res, err)
		}
	})
	t.Run("past 10 s behind the reader answers ErrStarting", func(t *testing.T) {
		r := newGrantRig(t)
		c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		before, _ := r.subscription(c.ID)
		r.h.SetHead(9)
		res, moved, err := r.rebindAsync(func() (toast.Rebound, error) {
			return r.svc.Rebind(t.Context(), session(alice, "s2"), r.proof(c), c.ID, toast.RebindRequest{Lang: "en"})
		}, nil)
		if !errors.Is(err, toast.ErrStarting) || moved < 10*time.Second {
			t.Errorf("Rebind behind the reader = %+v, %v after %v; want ErrStarting after 10 s", res, err, moved)
		}
		if after, _ := r.subscription(c.ID); !same(after, before) {
			t.Error("a rebind that timed out wrote the row")
		}
	})
	t.Run("a rebind behind the reader renews once the checkpoint reaches the head", func(t *testing.T) {
		r := newGrantRig(t)
		c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		r.h.SetHead(9)
		caught := false
		res, moved, err := r.rebindAsync(func() (toast.Rebound, error) {
			return r.svc.Rebind(t.Context(), session(alice, "s2"), r.proof(c), c.ID, toast.RebindRequest{Lang: "en"})
		}, func(moved time.Duration) {
			if moved >= 2*time.Second && !caught {
				caught = true
				r.update(func(tx *store.Tx) error { return tx.PutCursor(store.Cursor{Seq: 9}) })
			}
		})
		if err != nil || res.Outcome != toast.Renewed || moved >= 10*time.Second {
			t.Errorf("Rebind = %+v, %v after %v; want Renewed before 10 s", res, err, moved)
		}
	})
	t.Run("a head that cannot be read counts as behind", func(t *testing.T) {
		unreadable := errors.New("log unreadable")
		r := newGrantRig(t, WithConfig(func(cfg *toast.Config) {
			cfg.Head = func(ctx context.Context, tx *sqlitestore.Tx) (uint64, error) {
				_, err := tx.ExecContext(ctx, "select no_such_column from toast_log") // ends the save as well
				return 0, errors.Join(unreadable, err)
			}
		}))
		_, _, err := r.rebindAsync(func() (toast.Rebound, error) {
			return r.svc.Rebind(t.Context(), testdata.Session(alice), &toast.Proof{Installation: strings.Repeat("a", 32)}, "id", toast.RebindRequest{Lang: "en"})
		}, nil)
		if !errors.Is(err, toast.ErrStarting) || !errors.Is(err, unreadable) {
			t.Errorf("Rebind with no head = %v, want ErrStarting wrapping the head's error", err)
		}
	})
}

func TestStop(t *testing.T) {
	confirm := func(called *int, answer error) func(context.Context) error {
		return func(context.Context) error {
			*called++
			return answer
		}
	}
	t.Run("this installation's grant is its Off and writes no marker", func(t *testing.T) {
		r := newGrantRig(t)
		c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		called := 0
		if err := r.svc.Stop(t.Context(), testdata.Session(alice), r.proof(c), c.ID, confirm(&called, errors.New("step up"))); err != nil {
			t.Fatalf("Stop = %v", err)
		}
		if called != 0 {
			t.Error("this device's Off asked for step-up")
		}
		if _, found := r.subscription(c.ID); found {
			t.Error("the grant is still stored")
		}
		if inst, _ := r.installation(c.Installation); !inst.StoppedAt.IsZero() || !inst.EndedAt.Equal(r.clock.Now()) {
			t.Errorf("the installation = %+v, want no stop marker and ended now", inst)
		}
	})
	t.Run("another installation's grant calls confirmOther and writes the stop marker", func(t *testing.T) {
		r := newGrantRig(t)
		here := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		there := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
		for name, proof := range map[string]*toast.Proof{"with this device's proof": r.proof(here), "with no proof": nil} {
			t.Run(name, func(t *testing.T) {
				refused := errors.New("step up")
				called := 0
				if err := r.svc.Stop(t.Context(), testdata.Session(alice), proof, there.ID, confirm(&called, refused)); !errors.Is(err, refused) || called != 1 {
					t.Errorf("Stop with a refusing confirmOther = %v after %d calls, want its error after 1", err, called)
				}
				if _, found := r.subscription(there.ID); !found {
					t.Error("a refused stop ended the grant")
				}
			})
		}
		called := 0
		if err := r.svc.Stop(t.Context(), testdata.Session(alice), r.proof(here), there.ID, confirm(&called, nil)); err != nil || called != 1 {
			t.Fatalf("Stop = %v after %d calls, want nil after 1", err, called)
		}
		if _, found := r.subscription(there.ID); found {
			t.Error("the stopped grant is still stored")
		}
		inst, _ := r.installation(there.Installation)
		if !inst.StoppedAt.Equal(r.clock.Now()) || !inst.EndedAt.Equal(r.clock.Now()) {
			t.Errorf("the stopped installation = %+v, want its stop marker and ended now", inst)
		}
		if _, found := r.subscription(here.ID); !found {
			t.Error("this device's grant ended too")
		}
	})
	t.Run("Stop is idempotent and another account's id answers ErrNotFound", func(t *testing.T) {
		r := newGrantRig(t)
		c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		if err := r.svc.Stop(t.Context(), testdata.Session(bob), nil, c.ID, confirm(new(int), nil)); !errors.Is(err, toast.ErrNotFound) {
			t.Errorf("bob's stop of alice's grant = %v, want ErrNotFound", err)
		}
		for range 2 {
			if err := r.svc.Stop(t.Context(), testdata.Session(alice), r.proof(c), c.ID, nil); err != nil {
				t.Errorf("Stop = %v, want nil both times", err)
			}
		}
	})
}

func TestGrants(t *testing.T) {
	r := newGrantRig(t)
	older := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
	r.advance(time.Hour)
	newer := r.subscribe(session(alice, "session-2"), subscribeReq(newDevice(t, 2)))
	r.advance(time.Hour)
	ended := r.subscribe(session(alice, "session-3"), subscribeReq(newDevice(t, 3)))
	r.subscribe(testdata.Session(bob), subscribeReq(newDevice(t, 4)))
	r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
		return s.EndGrants(ctx, tx, toast.End{Account: alice, Seq: 6, Sessions: []string{"session-3"}})
	})
	got, err := r.svc.Grants(t.Context(), testdata.Session(alice), r.proof(older))
	if err != nil {
		t.Fatalf("Grants: %v", err)
	}
	want := []toast.Grant{
		{ID: newer.ID, Device: "Safari on macOS", CreatedAt: serviceStart.Add(time.Hour), RenewedAt: serviceStart.Add(time.Hour)},
		{ID: older.ID, Device: "Firefox on Linux", CreatedAt: serviceStart, RenewedAt: serviceStart, Current: true},
	}
	if !same(got, want) {
		t.Errorf("Grants = %+v, want %+v, the ended %s left out", got, want, ended.ID)
	}
	wrong := *r.proof(older)
	wrong.Secret[1] ^= 1
	got, _ = r.svc.Grants(t.Context(), testdata.Session(alice), &wrong)
	for _, g := range got {
		if g.Current {
			t.Errorf("a wrong proof marked %s current", g.ID)
		}
	}
}

func TestKeyInfo(t *testing.T) {
	r := newRig(t)
	if _, err := r.svc.Key(t.Context()); !errors.Is(err, toast.ErrStarting) {
		t.Errorf("Key before Ready = %v, want ErrStarting", err)
	}
	r.svc.MarkReady()
	r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
		return s.Advance(ctx, tx, toast.Cursor{Seq: 3, Epoch: "epoch-1"})
	})
	k, err := r.svc.Key(t.Context())
	row, _ := serverKey(t, r.db)
	want := toast.KeyInfo{PublicKey: base64.RawURLEncoding.EncodeToString(row.Public), KeyID: row.KeyID, AccountsEpoch: "epoch-1"}
	if err != nil || k != want {
		t.Errorf("Key = %+v, %v; want %+v", k, err, want)
	}
}

func TestKeyWrapsAFailedRead(t *testing.T) {
	r := newGrantRig(t)
	mend := storetest.FailReads(t, r.db, errReadDown)
	_, err := r.svc.Key(t.Context())
	mend()
	if !errors.Is(err, toast.ErrStarting) || !errors.Is(err, errReadDown) {
		t.Errorf("Key with the store's reads down = %v, want ErrStarting wrapping the read's error", err)
	}
}

// grantCalls are the calls that make or renew alice's grant from session-alice,
// each on dev, whose grant is c. Resubscribe comes with new keys, so it writes.
func grantCalls(t *testing.T, dev toast.Subscription) map[string]func(*rig, toast.Created) error {
	t.Helper()
	me, another, renewed := testdata.Session(alice), newDevice(t, 2), dev
	renewed.Auth = newAuth(t)
	return map[string]func(*rig, toast.Created) error{
		"Subscribe": func(r *rig, _ toast.Created) error {
			_, err := r.svc.Subscribe(r.t.Context(), me, subscribeReq(another))
			return err
		},
		"Resubscribe": func(r *rig, c toast.Created) error {
			_, err := r.svc.Resubscribe(r.t.Context(), me, r.proof(c), subscribeReq(renewed))
			return err
		},
		"Rebind": func(r *rig, c toast.Created) error {
			_, err := r.svc.Rebind(r.t.Context(), me, r.proof(c), c.ID, toast.RebindRequest{Lang: "en"})
			return err
		},
	}
}

// TestSignedOutMeanwhile ends the session after the app's check of the call and
// while the call waits for the log: it gets no grant, and its ended one stays
// ended.
func TestSignedOutMeanwhile(t *testing.T) {
	dev := newDevice(t, 1)
	for name, call := range grantCalls(t, dev) {
		t.Run(name, func(t *testing.T) {
			var out atomic.Bool
			r := newGrantRig(t, WithConfig(func(cfg *toast.Config) {
				cfg.SignedIn = func(_ context.Context, _ *sqlitestore.Tx, p toast.Principal) (bool, error) {
					return !out.Load() || p.Session != "session-alice", nil
				}
			}))
			c := r.subscribe(testdata.Session(alice), subscribeReq(dev))
			r.h.SetHead(6)
			_, moved, err := r.rebindAsync(func() (toast.Rebound, error) { return toast.Rebound{}, call(r, c) }, func(moved time.Duration) {
				if moved < time.Second || out.Swap(true) {
					return
				}
				r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
					return errors.Join(
						s.EndGrants(ctx, tx, toast.End{Account: alice, Seq: 6, Sessions: []string{"session-alice"}}),
						s.Advance(ctx, tx, toast.Cursor{Seq: 6}),
					)
				})
			})
			if !errors.Is(err, toast.ErrSignedOut) || moved < time.Second {
				t.Errorf("%s = %v after %v, want ErrSignedOut once the log is read", name, err, moved)
			}
			if row, _ := r.subscription(c.ID); row.EndSeq != 6 || r.subscriptionCount() != 1 {
				t.Errorf("the grant = ended by %d of %d, want still ended by 6 and no other", row.EndSeq, r.subscriptionCount())
			}
		})
	}
}

// TestSignedOutAfterTheQuestion ends the session in another file right after
// SignedIn has answered, which no save of toast's can hold up: the end in the
// log still takes the grant.
func TestSignedOutAfterTheQuestion(t *testing.T) {
	dev := newDevice(t, 1)
	for name, call := range grantCalls(t, dev) {
		t.Run(name, func(t *testing.T) {
			var (
				r     *rig
				armed bool
				asked *sqlitestore.Tx
			)
			r = newGrantRig(t, WithConfig(func(cfg *toast.Config) {
				head := cfg.Head
				cfg.Head = func(ctx context.Context, tx *sqlitestore.Tx) (uint64, error) {
					asked = tx
					return head(ctx, tx)
				}
				cfg.SignedIn = func(_ context.Context, tx *sqlitestore.Tx, _ toast.Principal) (bool, error) {
					if tx != asked {
						t.Error("SignedIn was asked before the head, or in another save")
					}
					if armed {
						r.h.SetHead(6)
					}
					return true, nil
				}
			}))
			c := r.subscribe(testdata.Session(alice), subscribeReq(dev))
			armed = true
			if err := call(r, c); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			r.endGrants(toast.End{Account: alice, Seq: 6, Sessions: []string{"session-alice"}})
			live, err := r.svc.Grants(t.Context(), testdata.Session(alice), nil)
			if err != nil || len(live) != 0 {
				t.Errorf("live grants after the end = %+v, %v; want none", live, err)
			}
		})
	}
}
