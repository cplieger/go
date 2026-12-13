package scheduler_test

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/internal/memstore"
)

func TestStartedCarriesTheAnsweredRecord(t *testing.T) {
	t.Run("a new job answers the record Insert stored", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			s := r.start(t, keyed(api("scan", "source:a", "alice", payload{Gate: make(chan struct{})}), "k1"))
			if s.Joined || s.Replayed || s.Record.ID != s.Job || s.Record.State != scheduler.StateQueued {
				t.Fatalf("a new start = %+v, want its own queued record, neither joined nor replayed", s)
			}
			stored := r.rec(t, s.Job)
			if !s.Record.QueuedAt.Equal(stored.QueuedAt) || s.Record.Key == nil || *s.Record.Key != *stored.Key {
				t.Errorf("Started.Record queued %v key %+v, want the store's stamp %v and key %+v",
					s.Record.QueuedAt, s.Record.Key, stored.QueuedAt, stored.Key)
			}
		})
	})

	t.Run("a key replay answers the stored record, replayed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			cfg := scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}}
			before, stop := base.openUntil(t, cfg)
			first := before.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			stop()
			r := (&rig{store: base.store, log: &runLog{}}).open(t, cfg)
			s := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			if s.Job != first.Job || !s.Joined || !s.Replayed {
				t.Fatalf("the resend = %+v, want the first job %s, joined and replayed", s, first.Job)
			}
			if want := r.rec(t, first.Job); !reflect.DeepEqual(s.Record, want) {
				t.Errorf("Started.Record = %+v, want the stored %+v", s.Record, want)
			}
		})
	})

	t.Run("a resend while its job runs answers that job, replayed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			first := r.start(t, keyed(api("scan", "source:a", "alice", payload{Gate: make(chan struct{})}), "k1"))
			synctest.Wait()
			s := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			if s.Job != first.Job || !s.Joined || !s.Replayed || s.Record.ID != first.Job {
				t.Errorf("the resend = %+v, want the running job %s, joined and replayed", s, first.Job)
			}
		})
	})

	t.Run("an admission a hold ends answers the record Insert stored", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, r := gatedRig(t, 0)
			g := s.gate(memstore.OpInsert)
			started := startAsync(t.Context(), r.ex, api("scan", "source:a", "alice", payload{}))
			<-g.entered
			if h := s.quietWhile(t, g, holdAsync(t.Context(), r.ex), "Hold(all)"); h.err != nil {
				t.Fatalf("Hold(all) = %v, want nil", h.err)
			}
			a := <-started
			if a.err != nil {
				t.Fatalf("Start whose record a hold overtook = %v, want nil", a.err)
			}
			stored := r.rec(t, a.s.Job)
			if a.s.Record.ID != a.s.Job || !a.s.Record.QueuedAt.Equal(stored.QueuedAt) {
				t.Errorf("Started.Record = %+v, want job %s queued at the store's %v", a.s.Record, a.s.Job, stored.QueuedAt)
			}
		})
	})

	t.Run("a resend behind its own record write joins it, replayed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, r := gatedRig(t, 0)
			g := s.gate(memstore.OpInsert)
			first := startAsync(t.Context(), r.ex, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			<-g.entered
			resend := startAsync(t.Context(), r.ex, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			close(g.release)
			a, b := <-first, <-resend
			if a.err != nil || b.err != nil || b.s.Job != a.s.Job || !b.s.Joined || !b.s.Replayed {
				t.Errorf("the resend = (%+v, %v) behind (%+v, %v), want the first job, joined and replayed", b.s, b.err, a.s, a.err)
			}
		})
	})

	t.Run("Insert answers a key the read missed, replayed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			store := memstore.New()
			r := (&rig{store: store, log: &runLog{}}).open(t, scheduler.Config[payload]{
				Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}, Records: staleKeys{store}, MaxQueued: 1,
			})
			first := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			want := r.rec(t, first.Job)
			s := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			if s.Job != first.Job || !s.Joined || !s.Replayed || !reflect.DeepEqual(s.Record, want) {
				t.Errorf("an admitted resend = %+v, want the stored %+v, joined and replayed", s, want)
			}
			gate := make(chan struct{})
			r.start(t, api("scan", "source:b", "bob", payload{Gate: gate}))
			synctest.Wait()
			r.start(t, api("scan", "source:c", "bob", payload{}))
			s, err := r.ex.Start(t.Context(), keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			if err != nil || s.Job != first.Job || !s.Joined || !s.Replayed || !reflect.DeepEqual(s.Record, want) {
				t.Errorf("a resend past MaxQueued = (%+v, %v), want the stored %+v, joined and replayed", s, err, want)
			}
			close(gate)
		})
	})

	t.Run("a join under another key, owner or a lapsed window is not replayed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			gate := make(chan struct{})
			first := r.start(t, keyed(api("scan", "source:a", "alice", payload{Gate: gate}), "k1"))
			synctest.Wait()
			check := func(name string, j scheduler.Job[payload]) {
				t.Helper()
				if s := r.start(t, j); s.Job != first.Job || !s.Joined || s.Replayed {
					t.Errorf("%s = %+v, want the running job %s, joined, not replayed", name, s, first.Job)
				}
			}
			check("another key", keyed(api("scan", "source:a", "alice", payload{}), "k2"))
			check("another owner's k1", keyed(api("scan", "source:a", "bob", payload{}), "k1"))
			time.Sleep(25 * time.Hour)
			check("k1 past its window", keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			close(gate)
		})
	})

	for _, kept := range []time.Duration{time.Hour, 0} {
		t.Run(fmt.Sprintf("a held proposal's join after its end answers the ended record, kept %v", kept), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &proposals{}
				k := p.spec("")
				k.Kept = kept
				r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{k}})
				first := r.start(t, api("align", "file:1/expect:7", "alice", payload{}))
				synctest.Wait()
				s := r.start(t, api("align", "file:1/expect:7", "alice", payload{}))
				if s.Job != first.Job || !s.Joined || s.Replayed {
					t.Fatalf("a start of the held proposal = %+v, want its job %s, joined", s, first.Job)
				}
				if got := s.Record; got.ID != first.Job || got.State != scheduler.StateEnded || got.End == nil || got.End.Result != scheduler.ResultOK || got.EndedAt.IsZero() {
					t.Errorf("Started.Record = %+v, want job %s ended ok", got, first.Job)
				}
				if kept > 0 {
					if want := r.rec(t, first.Job); !reflect.DeepEqual(s.Record, want) {
						t.Errorf("Started.Record = %+v, want the stored %+v", s.Record, want)
					}
				}
			})
		})
	}

	for _, c := range []struct {
		name  string
		fresh time.Duration
		after time.Duration // JoinUntil past the end
	}{
		{"with no Fresh, the proposal's expiry", 0, 15 * time.Minute},
		{"with a Fresh past the proposal's expiry, the window's end", time.Hour, time.Hour},
	} {
		t.Run("a held proposal's join after its end answers JoinUntil "+c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &proposals{}
				k := p.spec("")
				if c.fresh > 0 {
					k.Fresh = func(string) time.Duration { return c.fresh }
				}
				r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{k}})
				gate := make(chan struct{})
				first := r.start(t, keyed(api("align", "file:1/expect:7", "alice", payload{Gate: gate}), "k1"))
				synctest.Wait()
				live := r.start(t, api("align", "file:1/expect:7", "alice", payload{}))
				close(gate)
				synctest.Wait()
				joined := r.start(t, api("align", "file:1/expect:7", "alice", payload{}))
				if want := r.rec(t, first.Job).EndedAt.Add(c.after); joined.Job != first.Job || !joined.JoinUntil.Equal(want) {
					t.Errorf("a join of the ended job = %+v, want JoinUntil %v", answerOf(joined), want)
				}
				replayed := r.start(t, keyed(api("align", "file:1/expect:7", "alice", payload{}), "k1"))
				for name, s := range map[string]scheduler.Started{"a new job": first, "a join while it runs": live, "a replay": replayed} {
					if !s.JoinUntil.IsZero() || s.Job != first.Job {
						t.Errorf("%s = %+v with JoinUntil %v, want job %s and none", name, answerOf(s), s.JoinUntil, first.Job)
					}
				}
			})
		})
	}

	t.Run("a join of a running proposal answers no JoinUntil while its scope's Fresh window is open", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := &proposals{}
			k := p.spec("")
			k.Fresh = func(string) time.Duration { return time.Hour }
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{k}})
			// alice's end opens the scope's Fresh window once bob's job runs:
			// ended before his Start, it would refuse him.
			aliceGate := make(chan struct{})
			r.start(t, api("align", "file:1/expect:7", "alice", payload{Gate: aliceGate}))
			gate := make(chan struct{})
			bob := r.start(t, api("align", "file:1/expect:7", "bob", payload{Gate: gate}))
			close(aliceGate)
			synctest.Wait()
			s := r.start(t, api("align", "file:1/expect:7", "bob", payload{}))
			if s.Job != bob.Job || !s.JoinUntil.IsZero() {
				t.Errorf("bob's join of his running job = %+v with JoinUntil %v, want job %s and none", answerOf(s), s.JoinUntil, bob.Job)
			}
			close(gate)
		})
	})

	t.Run("a resend while its job's record is written answers its queued position", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			store := &storedThenHeld{Store: memstore.New(), stored: make(chan struct{}), release: make(chan struct{})}
			r := (&rig{store: store.Store, log: &runLog{}}).open(t, scheduler.Config[payload]{
				Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}, Records: store,
			})
			gate := make(chan struct{})
			r.start(t, api("scan", "source:b", "bob", payload{Gate: gate}))
			synctest.Wait()
			r.start(t, api("scan", "source:c", "bob", payload{}))
			first := startAsync(t.Context(), r.ex, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			<-store.stored
			resend := startAsync(t.Context(), r.ex, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			close(store.release)
			a, b := <-first, <-resend
			if a.err != nil || b.err != nil || b.s.Job != a.s.Job || !b.s.Replayed || b.s.Position != 1 {
				t.Errorf("the resend = (%+v, %v) of (%+v, %v), want the first job replayed at Position 1", answerOf(b.s), b.err, answerOf(a.s), a.err)
			}
			close(gate)
		})
	})

	t.Run("a replay through a held proposal's join answers no JoinUntil", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := &proposals{}
			store := memstore.New()
			r := (&rig{store: store, log: &runLog{}}).open(t, scheduler.Config[payload]{
				Kinds: []scheduler.KindSpec[payload]{p.spec("")}, Records: staleKeys{store},
			})
			first := r.start(t, keyed(api("align", "file:1/expect:7", "alice", payload{}), "k1"))
			synctest.Wait()
			s := r.start(t, keyed(api("align", "file:1/expect:7", "alice", payload{}), "k1"))
			if s.Job != first.Job || !s.Replayed || !s.JoinUntil.IsZero() {
				t.Errorf("the resend = %+v with JoinUntil %v, want the first job, replayed, and none", answerOf(s), s.JoinUntil)
			}
		})
	})

	t.Run("a join answers the joined job's record, not replayed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			r.start(t, api("scan", "source:a", "alice", payload{Gate: make(chan struct{})}))
			synctest.Wait()
			queued := r.start(t, keyed(api("scan", "source:b", "alice", payload{}), "k1"))
			s := r.start(t, keyed(api("scan", "source:b", "bob", payload{}), "k2"))
			if s.Job != queued.Job || !s.Joined || s.Replayed {
				t.Fatalf("a start of a queued scope = %+v, want the queued job %s, joined, not replayed", s, queued.Job)
			}
			if want := r.rec(t, queued.Job); !reflect.DeepEqual(s.Record, want) {
				t.Errorf("Started.Record = %+v, want the queued job's %+v", s.Record, want)
			}
		})
	})
}

// staleKeys is a store whose ByKey misses every key, as a read racing the
// key's own Insert does.
type staleKeys struct{ *memstore.Store }

func (staleKeys) ByKey(context.Context, string, string, string) (scheduler.Record, bool, error) {
	return scheduler.Record{}, false, nil
}

// storedThenHeld is a store whose first keyed Insert stores its record and
// then holds its answer until release closes.
type storedThenHeld struct {
	*memstore.Store
	stored, release chan struct{}
	once            sync.Once
}

func (s *storedThenHeld) Insert(ctx context.Context, rec scheduler.Record, key *scheduler.Key) (scheduler.Record, bool, error) {
	stored, replayed, err := s.Store.Insert(ctx, rec, key)
	if key != nil {
		s.once.Do(func() {
			close(s.stored)
			<-s.release
		})
	}
	return stored, replayed, err
}
