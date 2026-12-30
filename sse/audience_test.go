package sse

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// wireFrame is one block of a stream as a client parses it.
type wireFrame struct {
	id    string
	event string
	data  string
	mark  bool
}

// nextFrame reads the stream's next block that is not a keepalive, failing
// after a bounded number of keepalives so a frame that never comes ends the
// test.
func nextFrame(t *testing.T, sc *bufio.Scanner) wireFrame {
	t.Helper()
	for range 64 {
		block := nextBlock(t, sc)
		if strings.HasPrefix(block[0], ":") {
			continue
		}
		var f wireFrame
		for _, l := range block {
			switch {
			case strings.HasPrefix(l, "id: "):
				f.id = strings.TrimPrefix(l, "id: ")
			case strings.HasPrefix(l, "event: "):
				f.event = strings.TrimPrefix(l, "event: ")
			case strings.HasPrefix(l, "data: "):
				f.data = strings.TrimPrefix(l, "data: ")
			}
		}
		if f.event == defaultKeepaliveEvent {
			continue
		}
		f.mark = len(block) == 1 && f.id != ""
		return f
	}
	t.Fatal("64 keepalives and no frame")
	return wireFrame{}
}

func cursorOf(t *testing.T, id string) Cursor {
	t.Helper()
	c, err := ParseCursor(id)
	if err != nil {
		t.Fatalf("id %q: %v", id, err)
	}
	return c
}

// stream is one open connection after its hello.
type stream struct {
	resp  *http.Response
	sc    *bufio.Scanner
	hello Hello
}

func connectTo(t *testing.T, srv *httptest.Server, header http.Header) stream {
	t.Helper()
	resp, sc := openStream(t, srv, srv.URL, header) //nolint:bodyclose // the caller closes it through stream.close
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("connect status = %d, want 200", resp.StatusCode)
	}
	hello, _ := readHello(t, sc)
	return stream{resp: resp, sc: sc, hello: hello}
}

func (s stream) close() { s.resp.Body.Close() }

func publishOn(t *testing.T, h *Hub, topic, data string) {
	t.Helper()
	if err := h.Publish(Event{Topic: topic, Data: []byte(data)}); err != nil {
		t.Fatalf("Publish(%q, %q): %v", topic, data, err)
	}
}

func lastEventID(id string) http.Header { return http.Header{"Last-Event-ID": {id}} }

// Frames on another grant's topic and that grant's connections
// move nothing a connection under grant ta observes.
func TestAudience_otherGrantsMoveNothingAObserves(t *testing.T) {
	quiet := runOtherGrantScript(t, 0)
	noisy := runOtherGrantScript(t, 50)
	if !slices.Equal(quiet, noisy) {
		t.Errorf("A's observations differ with B's traffic:\nquiet %q\nnoisy %q", quiet, noisy)
	}
}

func runOtherGrantScript(t *testing.T, noise int) (obs []string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
		srvA := startServer(t, h, Topics("ta"))
		srvB := startServer(t, h, Topics("tb"))
		bNoise := func() {
			for i := range noise {
				publishOn(t, h, "tb", fmt.Sprintf("b%d", i))
			}
		}
		a := connectTo(t, srvA, nil)
		epoch := a.hello.Epoch
		obs = append(obs, fmt.Sprintf("hello %d %d %s", a.hello.Floor, a.hello.Head, a.hello.Verdict))
		b := connectTo(t, srvB, nil)
		defer b.close()
		bNoise()
		publishOn(t, h, "", "broadcast")
		bNoise()
		publishOn(t, h, "ta", "a1")
		bNoise()
		var last string
		for range 2 {
			f := nextFrame(t, a.sc)
			c := cursorOf(t, f.id)
			if c.Epoch != epoch {
				t.Errorf("A's frame %q carries epoch %q, want its hello's %q", f.data, c.Epoch, epoch)
			}
			obs = append(obs, fmt.Sprintf("frame %d %s", c.Offset, f.data))
			last = f.id
		}
		a.close()
		awaitClients(t, h, 1)
		bNoise()
		publishOn(t, h, "ta", "a2")
		a2 := connectTo(t, srvA, lastEventID(last))
		defer a2.close()
		if a2.hello.Epoch != epoch {
			t.Errorf("A's reconnect epoch = %q, want %q", a2.hello.Epoch, epoch)
		}
		obs = append(obs, fmt.Sprintf("hello %d %d %s %t", a2.hello.Floor, a2.hello.Head, a2.hello.Verdict, a2.hello.Resumed))
		f := nextFrame(t, a2.sc)
		obs = append(obs, fmt.Sprintf("replay %d %s", cursorOf(t, f.id).Offset, f.data))
		pos := h.Position(Topics("ta"))
		if pos.Epoch != epoch {
			t.Errorf("Position(ta) epoch = %q, want %q", pos.Epoch, epoch)
		}
		obs = append(obs, fmt.Sprintf("position %d %d", pos.Floor, pos.Head))
		digest := mustDigestHandlerFor(t, h, func(*http.Request) Scope { return Topics("ta") }, staticResolver(nil))
		_, got := postDigest(t, digest, digestBody(t, epoch))
		if got["epoch"] != epoch {
			t.Errorf("digest epoch = %v, want %q", got["epoch"], epoch)
		}
		obs = append(obs, fmt.Sprintf("digest %v %v %v", got["floor"], got["head"], got["must_refetch"]))

		want := uint64(1)
		for range 4*noise + 1 {
			f := nextFrame(t, b.sc)
			if got := cursorOf(t, f.id).Offset; got != want {
				t.Fatalf("B's frame %q offset = %d, want %d (B's audience counts only broadcasts and tb)", f.data, got, want)
			}
			want++
		}
	})
	return obs
}

// A connection whose live scope is its whole grant writes no mark, and
// its cursor stays inside its own ring however much another grant publishes.
func TestAudience_wholeGrantWritesNoMarks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := bareHub(t, WithReplay(16), WithReplayTTL(replayTTL))
		h.Position(Topics("tb"))
		srv := startServer(t, h, Topics("ta"))
		a := connectTo(t, srv, nil)
		publishOn(t, h, "ta", "a0")
		if f := nextFrame(t, a.sc); f.data != "a0" {
			t.Fatalf("first frame = %+v, want a0", f)
		}
		for i := range 2000 {
			publishOn(t, h, "tb", fmt.Sprint(i))
		}
		time.Sleep(3 * scopeMarkInterval)
		publishOn(t, h, "ta", "a1")
		f := nextFrame(t, a.sc)
		if f.mark || f.data != "a1" {
			t.Fatalf("next block after 2,000 tb frames = %+v, want the a1 frame and no mark", f)
		}
		a.close()
		awaitClients(t, h, 0)
		publishOn(t, h, "ta", "a2")
		a2 := connectTo(t, srv, lastEventID(f.id))
		defer a2.close()
		if a2.hello.Verdict != VerdictResumed {
			t.Errorf("reconnect verdict = %s, want resumed", a2.hello.Verdict)
		}
		if f := nextFrame(t, a2.sc); f.data != "a2" {
			t.Errorf("replay = %+v, want a2", f)
		}
	})
}

// A narrowed connection's marks carry its audience's head, which steps on
// every topic of the grant and broadcasts and never on another topic; the
// scope POST answers the same head.
func TestAudience_marksCarryTheAudienceHead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
		handler, err := h.ScopeHandler(func(*http.Request, any) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		srv := startServer(t, h, Topics("a", "b"), WithRequestScope("p"))
		s := connectTo(t, srv, http.Header{scopeHeader: {`["a"]`}})
		defer s.close()
		publishOn(t, h, "b", "b1")
		publishOn(t, h, "c", "c1")
		publishOn(t, h, "", "broadcast")
		f := nextFrame(t, s.sc)
		for f.mark { // one can be due between two of the sends
			f = nextFrame(t, s.sc)
		}
		if f.data != "broadcast" || cursorOf(t, f.id).Offset != 2 {
			t.Fatalf("first frame = %+v, want the broadcast at offset 2", f)
		}
		publishOn(t, h, "b", "b2")
		publishOn(t, h, "c", "c2")
		publishOn(t, h, "c", "c3")
		time.Sleep(2 * scopeMarkInterval)
		f = nextFrame(t, s.sc)
		if !f.mark || cursorOf(t, f.id).Offset != 3 {
			t.Fatalf("block after b, c, c = %+v, want a mark at offset 3", f)
		}
		rec := postScope(handler, http.MethodPost, "application/json", fmt.Sprintf(`{"conn":%q,"seq":1,"topics":["b"]}`, s.hello.Conn))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"offset":"3"`) {
			t.Errorf("scope POST = %d %s, want 200 at offset 3", rec.Code, rec.Body)
		}
		if got := h.Position(Topics("a", "b")).Head; got != 3 {
			t.Errorf("Position(a, b).Head = %d, want 3", got)
		}
	})
}

// A cursor from one grant presented under a narrower
// one replays nothing.
func TestAudience_cursorFromAnotherGrantStartsFresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
		wide := startServer(t, h, Topics("a", "b"))
		narrow := startServer(t, h, Topics("a"))
		s := connectTo(t, wide, nil)
		publishOn(t, h, "a", "a1")
		f := nextFrame(t, s.sc)
		s.close()
		awaitClients(t, h, 0)
		publishOn(t, h, "a", "a2")
		s2 := connectTo(t, narrow, lastEventID(f.id))
		defer s2.close()
		if s2.hello.Verdict != VerdictEpochChanged || s2.hello.Resumed {
			t.Fatalf("hello under a narrower grant = %s resumed %t, want epoch_changed and not resumed", s2.hello.Verdict, s2.hello.Resumed)
		}
		publishOn(t, h, "", "live")
		if f := nextFrame(t, s2.sc); f.data != "live" {
			t.Errorf("first frame after the hello = %+v, want the live broadcast (no replay)", f)
		}
	})
}

// subscribeUnder subscribes one internal connection under grant with cur.
func subscribeUnder(t *testing.T, h *Hub, grant Scope, cur Cursor, present bool) *subscription {
	t.Helper()
	sub, err := h.subscribe(grantReq(grant), cur, present)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { leave(h, sub.c) })
	return sub
}

// Audience identity.
func TestAudience_identity(t *testing.T) {
	h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
	ab := h.Position(Topics("a", "b")).Epoch
	for _, g := range []Scope{Topics("b", "a"), Topics("a", "a", "b")} {
		if got := h.Position(g).Epoch; got != ab {
			t.Errorf("epoch of %v = %q, want Topics(a, b)'s %q", g.topics, got, ab)
		}
	}
	publishOn(t, h, "a", "a1")
	publishOn(t, h, "b", "b1")
	sub := subscribeUnder(t, h, Topics("a", "a", "b"), Cursor{Epoch: ab, Offset: 1}, true)
	if sub.hello.Verdict != VerdictResumed || len(sub.replay) != 1 {
		t.Errorf("a cursor of Topics(b, a) under Topics(a, a, b) = %s with %d replayed, want resumed with 1", sub.hello.Verdict, len(sub.replay))
	}

	broadcasts := h.Position(Scope{}).Epoch
	for _, g := range []Scope{Topics(), Topics("")} {
		if got := h.Position(g).Epoch; got != broadcasts {
			t.Errorf("epoch of %v = %q, want the zero Scope's %q", g.topics, got, broadcasts)
		}
	}

	joined, split := h.Position(Topics("a,b")).Epoch, h.Position(Topics("a", "b")).Epoch
	if joined == split {
		t.Errorf("Topics(\"a,b\") and Topics(\"a\", \"b\") share epoch %q, want two audiences", joined)
	}
	publishOn(t, h, "a,b", "joined")
	publishOn(t, h, "a", "split")
	if got := h.Snapshot(Topics("a,b")); len(got) != 1 || string(got[0].Event.Data) != "joined" {
		t.Errorf("Snapshot(\"a,b\") = %+v, want the joined frame only", got)
	}
	if got := h.Snapshot(Topics("a", "b")); len(got) != 3 || string(got[2].Event.Data) != "split" {
		t.Errorf("Snapshot(a, b) = %+v, want a1, b1 and split", got)
	}
	cross := subscribeUnder(t, h, Topics("a", "b"), Cursor{Epoch: joined, Offset: 1}, true)
	if cross.hello.Verdict != VerdictEpochChanged {
		t.Errorf("a Topics(\"a,b\") cursor under Topics(a, b) = %s, want epoch_changed", cross.hello.Verdict)
	}

	onlyA := bareHub(t)
	if onlyA.Position(All()).Epoch == onlyA.Position(Topics("a")).Epoch {
		t.Error("All() and Topics(a) share an epoch, want two audiences")
	}
}

// The audience key never collides two distinct topic sets.
func TestScopeKey_isInjective(t *testing.T) {
	scopes := []Scope{All(), Topics(), Topics("a,b"), Topics("a", "b"), Topics("ab"), Topics("a", "bc"), Topics("ab", "c"), Topics("\x01a")}
	seen := map[string]int{}
	for i, s := range scopes {
		if j, dup := seen[s.key()]; dup {
			t.Errorf("scopes %d and %d share key %q", j, i, s.key())
		}
		seen[s.key()] = i
	}
	if Topics("b", "a").key() != Topics("a", "b", "a").key() || (Scope{}).key() != Topics("").key() {
		t.Error("equal topic sets encode to different keys")
	}
}

// A broadcast steps each audience's own head once and sits once in each
// ring.
func TestAudience_broadcastStepsEveryAudienceOnce(t *testing.T) {
	h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
	grants := []Scope{All(), Topics("x"), Topics("y")}
	for _, g := range grants {
		h.Position(g)
	}
	publishOn(t, h, "x", "x1")
	publishOn(t, h, "", "broadcast")
	for i, want := range []uint64{2, 2, 1} {
		if got := h.Position(grants[i]).Head; got != want {
			t.Errorf("head of grant %d = %d, want %d", i, got, want)
		}
		snap := h.Snapshot(grants[i])
		if n := len(snap); n != int(want) || string(snap[n-1].Event.Data) != "broadcast" || snap[n-1].Offset != want {
			t.Errorf("ring of grant %d = %+v, want the broadcast once at offset %d", i, snap, want)
		}
	}
}

// A frame no audience grants reaches no ring.
func TestAudience_ungrantedTopicMovesNothing(t *testing.T) {
	h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
	h.Position(Topics("x"))
	h.Position(Topics("y"))
	if err := h.Publish(Event{Topic: "zz", Data: []byte("nobody")}); err != nil {
		t.Fatalf("Publish on an ungranted topic = %v, want nil", err)
	}
	for _, g := range []Scope{Topics("x"), Topics("y")} {
		if pos := h.Position(g); pos.Head != 0 || pos.Floor != 0 {
			t.Errorf("Position(%v) = %+v, want head 0", g.topics, pos)
		}
	}
}

// Position creates the audience a later connection joins.
func TestAudience_positionCreatesTheAudience(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := bareHub(t)
		pos := h.Position(Topics("x"))
		if pos.Head != 0 || !isEpoch(pos.Epoch) {
			t.Fatalf("Position(x) = %+v, want a fresh epoch at head 0", pos)
		}
		s := connectTo(t, startServer(t, h, Topics("x")), nil)
		defer s.close()
		if s.hello.Epoch != pos.Epoch {
			t.Errorf("hello epoch = %q, want Position's %q", s.hello.Epoch, pos.Epoch)
		}
	})
}

// mustDigestHandlerFor builds a digest handler under grant.
func mustDigestHandlerFor(t testing.TB, h *Hub, grant func(*http.Request) Scope, resolve Resolver) http.Handler {
	t.Helper()
	handler, err := h.DigestHandler(grant, resolve)
	if err != nil {
		t.Fatalf("DigestHandler: %v", err)
	}
	return handler
}

// A digest is judged and positioned at the caller's audience.
func TestAudience_digestAtTheCallersAudience(t *testing.T) {
	h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
	other := h.Position(All()).Epoch
	publishOn(t, h, "ta", "a1")
	mine := h.Position(Topics("ta"))
	digest := mustDigestHandlerFor(t, h, func(*http.Request) Scope { return Topics("ta") },
		staticResolver(map[Subject]State{{Kind: "chat", Ref: "c1"}: current("chat", "c1", "1")}))
	_, got := postDigest(t, digest, digestBody(t, other, Held{Subject{"chat", "c1"}, "1"}))
	if got["must_refetch"] != true || got["epoch"] != mine.Epoch || got["head"] != fmt.Sprint(mine.Head) {
		t.Errorf("digest with another audience's epoch = %v, want must_refetch at epoch %q head %d", got, mine.Epoch, mine.Head)
	}
	_, got = postDigest(t, digest, digestBody(t, other))
	if got["must_refetch"] != false || got["checked"] != float64(0) || got["epoch"] != mine.Epoch {
		t.Errorf("empty digest with another audience's epoch = %v, want checked 0, no refetch, at epoch %q", got, mine.Epoch)
	}
}

// The frame limit is fixed at MaxOffset's id width, so acceptance and
// what A reads do not depend on another audience's offsets.
func TestAudience_frameLimitIsFixed(t *testing.T) {
	h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
	h.Position(All())
	if err := h.Publish(Event{Data: dataOfFrameSize(MaxFrameBytes, digits(MaxOffset))}); err != nil {
		t.Errorf("a frame of MaxFrameBytes at MaxOffset's width = %v, want accepted", err)
	}
	if err := h.Publish(Event{Data: dataOfFrameSize(MaxFrameBytes+1, digits(MaxOffset))}); !errors.Is(err, ErrFrameTooLarge) {
		t.Errorf("one byte more = %v, want ErrFrameTooLarge", err)
	}
	if got := h.Position(All()).Head; got != 1 {
		t.Errorf("head after the refusal = %d, want 1", got)
	}

	// Each candidate gets fresh audiences, so B's next offset is 9 or 10 when
	// that candidate is published.
	probe := func(bFrames int, data []byte) (string, error) {
		h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL), WithReplayMaxBytes(64*MaxFrameBytes))
		h.Position(Topics("ta"))
		h.Position(Topics("tb"))
		publishOn(t, h, "ta", "a")
		for range bFrames {
			publishOn(t, h, "tb", "b")
		}
		err := h.Publish(Event{Data: data})
		obs := fmt.Sprint(err)
		for _, e := range h.Snapshot(Topics("ta")) {
			obs += fmt.Sprintf(" %d:%d", e.Offset, len(e.Event.Data))
		}
		pos := h.Position(Topics("ta"))
		return obs + fmt.Sprintf(" %d-%d", pos.Floor, pos.Head), err
	}
	type candidate struct {
		name   string
		data   []byte
		refuse bool
	}
	var candidates []candidate
	for size := MaxFrameBytes - 20; size <= MaxFrameBytes+1; size++ {
		candidates = append(candidates, candidate{fmt.Sprint(size), dataOfFrameSize(size, digits(MaxOffset)), size > MaxFrameBytes})
	}
	candidates = append(candidates,
		candidate{"fits a one-digit id", dataOfFrameSize(MaxFrameBytes, 1), true},
		candidate{"fits a two-digit id", dataOfFrameSize(MaxFrameBytes, 2), true})
	for _, c := range candidates {
		nine, errNine := probe(8, c.data)
		ten, errTen := probe(9, c.data)
		if nine != ten {
			t.Errorf("%s: A's view differs across B's digit transition:\nnext 9  %s\nnext 10 %s", c.name, nine, ten)
		}
		if c.refuse && (!errors.Is(errNine, ErrFrameTooLarge) || !errors.Is(errTen, ErrFrameTooLarge)) {
			t.Errorf("%s: Publish = %v and %v, want ErrFrameTooLarge in both", c.name, errNine, errTen)
		}
		if c.refuse && nine != fmt.Sprint(errNine)+" 1:1 1-1" {
			t.Errorf("%s: A after the refusal = %q, want its one frame and head 1", c.name, nine)
		}
	}
}

// Each ring charges a broadcast its own encoded size, with its own id's width.
func TestAudience_ringChargesItsOwnIDWidth(t *testing.T) {
	h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
	h.Position(Topics("x"))
	h.Position(Topics("y"))
	for range 9 {
		publishOn(t, h, "x", "x")
	}
	beforeX, beforeY := ringBytes(h, Topics("x")), ringBytes(h, Topics("y"))
	publishOn(t, h, "", "broadcast")
	frame := frameSize(0, [][]byte{[]byte("broadcast")}, 0)
	if got := ringBytes(h, Topics("x")) - beforeX; got != frame+idLineBytes(2) {
		t.Errorf("x's ring charged %d, want %d (offset 10)", got, frame+idLineBytes(2))
	}
	if got := ringBytes(h, Topics("y")) - beforeY; got != frame+idLineBytes(1) {
		t.Errorf("y's ring charged %d, want %d (offset 1)", got, frame+idLineBytes(1))
	}
}

// Idle audiences retire, with a keepalive of one second and replay lifetime T.
func TestAudience_idleAudiencesRetire(t *testing.T) {
	const keepalive = time.Second
	ttl := replayTTLFloor(keepalive, defaultReconnectDelay)
	newHub := func(t *testing.T) *Hub {
		return bareHub(t, WithKeepalive(keepalive), WithReplay(16), WithReplayTTL(ttl))
	}
	leaveOnce := func(t *testing.T, h *Hub, n int) {
		for i := range n {
			sub, err := h.subscribe(grantReq(Topics(fmt.Sprintf("g%d", i))), Cursor{}, false)
			if err != nil {
				t.Fatal(err)
			}
			leave(h, sub.c)
		}
	}
	t.Run("quiet hub", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHub(t)
			leaveOnce(t, h, 1000)
			time.Sleep(ttl + keepalive + time.Millisecond)
			synctest.Wait()
			if n := audienceCount(h); n != 0 {
				t.Errorf("audiences after T plus one keepalive = %d, want 0", n)
			}
		})
	})
	t.Run("broadcasting hub", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHub(t)
			leaveOnce(t, h, 1000)
			for elapsed := time.Duration(0); elapsed <= ttl+keepalive; elapsed += time.Second {
				publishOn(t, h, "", "tick")
				time.Sleep(time.Second)
			}
			synctest.Wait()
			if n := audienceCount(h); n != 0 {
				t.Errorf("audiences after T plus one keepalive of broadcasts = %d, want 0", n)
			}
		})
	})
	t.Run("a connected audience is kept", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHub(t)
			sub := subscribeUnder(t, h, Topics("live"), Cursor{}, false)
			time.Sleep(2 * ttl)
			synctest.Wait()
			if got := h.Position(Topics("live")).Epoch; got != sub.hello.Epoch {
				t.Errorf("epoch of a connected audience past T = %q, want %q", got, sub.hello.Epoch)
			}
		})
	})
	t.Run("a reconnect within T resumes past another grant's traffic", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHub(t)
			h.Position(Topics("tb"))
			sub, err := h.subscribe(grantReq(Topics("ta")), Cursor{}, false)
			if err != nil {
				t.Fatal(err)
			}
			publishOn(t, h, "ta", "a1")
			leave(h, sub.c)
			for range 10000 {
				publishOn(t, h, "tb", "b")
			}
			time.Sleep(ttl / 2)
			again := subscribeUnder(t, h, Topics("ta"), Cursor{Epoch: sub.hello.Epoch, Offset: 1}, true)
			if again.hello.Verdict != VerdictResumed {
				t.Errorf("reconnect within T = %s, want resumed", again.hello.Verdict)
			}
		})
	})
	t.Run("a retired audience's cursor starts fresh", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHub(t)
			sub, err := h.subscribe(grantReq(Topics("ta")), Cursor{}, false)
			if err != nil {
				t.Fatal(err)
			}
			publishOn(t, h, "ta", "a1")
			leave(h, sub.c)
			time.Sleep(ttl + keepalive + time.Millisecond)
			again := subscribeUnder(t, h, Topics("ta"), Cursor{Epoch: sub.hello.Epoch, Offset: 1}, true)
			if again.hello.Verdict != VerdictEpochChanged || again.hello.Resumed || again.hello.Epoch == sub.hello.Epoch {
				t.Errorf("reconnect after T = %s resumed %t epoch %q, want epoch_changed with a fresh epoch", again.hello.Verdict, again.hello.Resumed, again.hello.Epoch)
			}
		})
	})
	t.Run("a Position-only audience retires", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHub(t)
			first := h.Position(Topics("p")).Epoch
			time.Sleep(ttl + keepalive + time.Millisecond)
			synctest.Wait()
			if n := audienceCount(h); n != 0 {
				t.Errorf("audiences after T = %d, want 0", n)
			}
			if got := h.Position(Topics("p")).Epoch; got == first {
				t.Errorf("Position after retirement = %q, want a fresh epoch", got)
			}
		})
	})
	t.Run("replay off retires after the floor", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := bareHub(t, WithKeepalive(keepalive))
			h.Position(Topics("p"))
			time.Sleep(replayTTLFloor(keepalive, defaultReconnectDelay) - keepalive)
			synctest.Wait()
			if n := audienceCount(h); n != 1 {
				t.Errorf("audiences inside the floor = %d, want 1", n)
			}
			time.Sleep(2*keepalive + time.Millisecond)
			synctest.Wait()
			if n := audienceCount(h); n != 0 {
				t.Errorf("audiences past the floor plus one keepalive = %d, want 0", n)
			}
		})
	})
}

// The retirement sweep is armed only while some audience has no connection,
// so a hub with none holds no timer.
func TestAudience_sweepArmedOnlyWhileAnAudienceIsIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := bareHub(t)
		if sweepArmed(h) {
			t.Fatal("a new hub holds a sweep timer")
		}
		sub, err := h.subscribe(grantReq(All()), Cursor{}, false)
		if err != nil {
			t.Fatal(err)
		}
		if sweepArmed(h) {
			t.Error("a hub whose only audience is connected holds a sweep timer")
		}
		h.Position(Topics("idle"))
		if !sweepArmed(h) {
			t.Error("a hub with an idle audience holds no sweep timer")
		}
		leave(h, sub.c)
		if err := h.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		if sweepArmed(h) {
			t.Error("a shut-down hub still holds a sweep timer")
		}
	})
}

// WithMaxClients caps each audience, so B holding or freeing its slot
// changes nothing about A's connects.
func TestAudience_clientBudgetIsPerAudience(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logger, _ := captureLog()
		h := bareHub(t, WithMaxClients(1), WithClientBuffer(2), WithLogger(logger))
		release := make(chan struct{})
		releaseB := sync.OnceFunc(func() { close(release) })
		defer releaseB()
		srvB := startServer(t, h, Topics("tb"), WithOnConnect(func(*Writer, Hello) error {
			<-release
			for range 3 {
				if err := h.Publish(Event{Topic: "tb", Data: []byte("burst")}); err != nil {
					return err
				}
			}
			return nil
		}))
		srvA := startServer(t, h, Topics("ta"))
		b := connectTo(t, srvB, nil)
		defer b.close()
		requireClients(t, h, 1)

		status := func() int {
			resp, _ := openStream(t, srvA, srvA.URL, nil)
			defer resp.Body.Close()
			return resp.StatusCode
		}
		a := connectTo(t, srvA, nil)
		defer a.close()
		if got := status(); got != http.StatusServiceUnavailable {
			t.Errorf("second A while B holds its slot = %d, want 503", got)
		}
		releaseB()
		readUntil(t, b.sc, func(l string) bool { return l == `data: {"reason":"slow"}` })
		awaitClients(t, h, 1)
		if got := status(); got != http.StatusServiceUnavailable {
			t.Errorf("second A after B was reset = %d, want 503", got)
		}
		publishOn(t, h, "ta", "still-open")
		if f := nextFrame(t, a.sc); f.data != "still-open" {
			t.Errorf("A's first connection = %+v, want it still open", f)
		}
	})
}

// Shutdown resets every audience's clients.
func TestAudience_shutdownResetsEveryAudience(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := bareHub(t)
		a := connectTo(t, startServer(t, h, Topics("a")), nil)
		defer a.close()
		b := connectTo(t, startServer(t, h, All()), nil)
		defer b.close()
		requireClients(t, h, 2)
		if err := h.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		for name, s := range map[string]stream{"Topics(a)": a, "All()": b} {
			if f := nextFrame(t, s.sc); f.event != resetEvent || f.data != `{"reason":"shutdown"}` {
				t.Errorf("%s after Shutdown = %+v, want sse:reset shutdown", name, f)
			}
		}
	})
}

// Snapshot evicts what passed the TTL, as Position does, on a connected
// audience no sweep visits.
func TestAudience_snapshotEvictsExpiredEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
		subscribeUnder(t, h, Topics("a"), Cursor{}, false)
		publishOn(t, h, "a", "a1")
		time.Sleep(replayTTL + time.Second)
		if got := h.Snapshot(Topics("a")); len(got) != 0 {
			t.Errorf("Snapshot past the TTL = %+v, want nothing", got)
		}
	})
}

// A digest whose audience retires while its resolver runs answers refetch at
// the new epoch, not its changes under it.
func TestAudience_digestAcrossRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const keepalive = time.Second
		ttl := replayTTLFloor(keepalive, defaultReconnectDelay)
		h := bareHub(t, WithKeepalive(keepalive), WithReplay(16), WithReplayTTL(ttl))
		before := h.Position(Topics("ta")).Epoch
		slow := func(context.Context, []Held) ([]State, error) {
			time.Sleep(2 * ttl)
			return []State{current("chat", "c1", "2")}, nil
		}
		digest := mustDigestHandlerFor(t, h, func(*http.Request) Scope { return Topics("ta") }, slow)
		_, got := postDigest(t, digest, digestBody(t, before, Held{Subject{"chat", "c1"}, "1"}))
		after := h.Position(Topics("ta")).Epoch
		if after == before {
			t.Fatalf("epoch after 2T = %q, want a fresh one", after)
		}
		if got["must_refetch"] != true || got["epoch"] != after || got["checked"] != float64(0) {
			t.Errorf("digest across retirement = %v, want must_refetch at epoch %q, checked 0", got, after)
		}
	})
}

// Snapshot reads one audience's ring with its offsets.
func TestAudience_snapshotIsTheGrantsRing(t *testing.T) {
	h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
	h.Position(Topics("a"))
	h.Position(Topics("b"))
	publishOn(t, h, "a", "a1")
	publishOn(t, h, "b", "b1")
	publishOn(t, h, "", "broadcast")
	got := h.Snapshot(Topics("a"))
	if len(got) != 2 || string(got[0].Event.Data) != "a1" || got[0].Offset != 1 || string(got[1].Event.Data) != "broadcast" || got[1].Offset != 2 {
		t.Errorf("Snapshot(a) = %+v, want a1 at 1 and the broadcast at 2", got)
	}
	if got := h.Snapshot(Topics("c")); len(got) != 0 {
		t.Errorf("Snapshot of an unused grant = %+v, want nothing", got)
	}
	publishOn(t, h, "c", "c1")
	if got := h.Snapshot(Topics("c")); len(got) != 1 || string(got[0].Event.Data) != "c1" {
		t.Errorf("Snapshot(c) after a publish on c = %+v, want c1", got)
	}
}

// The zero Scope and Topics() hear broadcasts only, and
// WithRequestScope under them cannot widen that.
func TestGrant_zeroScopeIsBroadcastsOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		grant  Scope
		header http.Header
		opts   []ServeOption
	}{
		"zero Scope":                  {grant: Scope{}},
		"Topics()":                    {grant: Topics()},
		"WithRequestScope under zero": {grant: Scope{}, header: http.Header{scopeHeader: {`["a"]`}}, opts: []ServeOption{WithRequestScope("p")}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := bareHub(t)
				s := connectTo(t, startServer(t, h, tc.grant, tc.opts...), tc.header)
				defer s.close()
				publishOn(t, h, "a", "on-a")
				publishOn(t, h, "", "broadcast")
				if f := nextFrame(t, s.sc); f.data != "broadcast" {
					t.Errorf("first frame = %+v, want the broadcast only", f)
				}
			})
		})
	}
}

// The client's scope is intersected with the grant.
func TestRequestScope_intersectsTheGrant(t *testing.T) {
	publishAll := func(t *testing.T, h *Hub) {
		for _, topic := range []string{"a", "b", "c", ""} {
			publishOn(t, h, topic, "on-"+topic)
		}
		publishOn(t, h, "", "end")
	}
	readToEnd := func(t *testing.T, s stream) (data []string, marks int) {
		for {
			f := nextFrame(t, s.sc)
			if f.mark {
				marks++
				continue
			}
			if f.data == "end" {
				return data, marks
			}
			data = append(data, f.data)
		}
	}
	t.Run("a header wider than the grant", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := bareHub(t)
			s := connectTo(t, startServer(t, h, Topics("a"), WithRequestScope("p")), http.Header{scopeHeader: {`["a","b"]`}})
			defer s.close()
			publishAll(t, h)
			if got, _ := readToEnd(t, s); !slices.Equal(got, []string{"on-a", "on-"}) {
				t.Errorf("delivered = %q, want on-a and the broadcast", got)
			}
		})
	})
	t.Run("no header is the whole grant", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := bareHub(t)
			s := connectTo(t, startServer(t, h, Topics("a"), WithRequestScope("p")), nil)
			defer s.close()
			publishAll(t, h)
			time.Sleep(2 * scopeMarkInterval)
			publishOn(t, h, "", "end")
			got, marks := readToEnd(t, s)
			if !slices.Equal(got, []string{"on-a", "on-"}) {
				t.Errorf("delivered = %q, want on-a and the broadcast", got)
			}
			if f := nextFrame(t, s.sc); f.data != "end" || marks != 0 {
				t.Errorf("after the first end: %+v with %d marks, want the second end and no mark", f, marks)
			}
		})
	})
	t.Run("a scope POST outside the grant", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := bareHub(t)
			handler, err := h.ScopeHandler(func(*http.Request, any) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			s := connectTo(t, startServer(t, h, Topics("a"), WithRequestScope("p")), http.Header{scopeHeader: {`["a","b"]`}})
			defer s.close()
			rec := postScope(handler, http.MethodPost, "application/json", fmt.Sprintf(`{"conn":%q,"seq":1,"topics":["b"]}`, s.hello.Conn))
			if rec.Code != http.StatusOK {
				t.Fatalf("scope POST = %d, want 200", rec.Code)
			}
			publishAll(t, h)
			if got, _ := readToEnd(t, s); !slices.Equal(got, []string{"on-"}) {
				t.Errorf("delivered = %q, want the broadcast only", got)
			}
		})
	})
	t.Run("a resume replays the intersection", func(t *testing.T) {
		for name, header := range map[string]string{"inside": `["a"]`, "wider": `["a","c"]`} {
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := bareHub(t, WithReplay(64), WithReplayTTL(replayTTL))
					srv := startServer(t, h, Topics("a", "b"), WithRequestScope("p"))
					first := connectTo(t, srv, http.Header{scopeHeader: {header}})
					publishOn(t, h, "a", "a0")
					f := nextFrame(t, first.sc)
					first.close()
					awaitClients(t, h, 0)
					for _, topic := range []string{"a", "b", "c", ""} {
						publishOn(t, h, topic, "on-"+topic)
					}
					s := connectTo(t, srv, http.Header{scopeHeader: {header}, "Last-Event-ID": {f.id}})
					defer s.close()
					publishOn(t, h, "", "end")
					if got, _ := readToEnd(t, s); !slices.Equal(got, []string{"on-a", "on-"}) {
						t.Errorf("replay = %q, want on-a and the broadcast", got)
					}
				})
			})
		}
	})
}
