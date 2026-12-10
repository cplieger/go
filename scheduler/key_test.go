package scheduler_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/internal/memstore"
)

// keyed is j carrying its owner's idempotency key with a day's window.
func keyed(j scheduler.Job[payload], key string) scheduler.Job[payload] {
	return keyedFor(j, key, [32]byte{1})
}

// keyedFor is keyed for the request whose fingerprint is fp.
func keyedFor(j scheduler.Job[payload], key string, fp [32]byte) scheduler.Job[payload] {
	j.Key = &scheduler.Key{Credential: j.Owner, Row: "scan.start", Key: key, Fingerprint: fp, Window: 24 * time.Hour}
	return j
}

func TestKeyedStartAnswersTheStoredJob(t *testing.T) {
	t.Run("a keyed start of a kind keeping no record needs no store", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			k := spec("scan", "heavy")
			k.Run, k.Kept = runOK, 0
			ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{k}})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			ran := make(chan struct{})
			go func() {
				defer close(ran)
				_ = ex.Run(ctx)
			}()
			defer func() { cancel(); <-ran }()
			s, err := ex.Start(t.Context(), keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			if err != nil || s.Job == "" || s.Joined || s.Replayed {
				t.Errorf("a keyed start with no store = (%+v, %v), want a new job, neither joined nor replayed", answerOf(s), err)
			}
		})
	})

	t.Run("a keyed start writes its key, valid until its queued time plus the window", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			s := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			rec := r.rec(t, s.Job)
			if rec.Key == nil {
				t.Fatal("the record holds no key, want the start's")
			}
			k := *rec.Key
			if k.Credential != "alice" || k.Row != "scan.start" || k.Key != "k1" || k.Fingerprint != [32]byte{1} || k.Window != 24*time.Hour {
				t.Errorf("the stored key = %+v, want alice's k1 on scan.start with its fingerprint and a day's window", k)
			}
			if want := rec.QueuedAt.Add(24 * time.Hour); !k.Until.Equal(want) {
				t.Errorf("the key's Until = %v, want %v: its record's QueuedAt plus the window", k.Until, want)
			}
		})
	})

	t.Run("a resend after a restart answers the stored job and runs nothing", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			cfg := scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}}
			before, stop := base.openUntil(t, cfg)
			gate := make(chan struct{})
			first := before.start(t, keyed(api("scan", "source:a", "alice", payload{Gate: gate}), "k1"))
			synctest.Wait()
			stop() // the restart finds the first job running

			reopened := &rig{store: base.store.Crash(), log: &runLog{}}
			reopened.store.Reopen()
			r := reopened.open(t, cfg)
			s := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			if s.Job != first.Job || !s.Joined || s.Position != 0 {
				t.Errorf("the resend = %+v, want the first job %s, joined", s, first.Job)
			}
			if ids := r.log.ids(); len(ids) != 0 {
				t.Errorf("Run called for %v after the restart, want never", ids)
			}
			if all := r.store.All(); len(all) != 1 {
				t.Errorf("%d records after the resend, want the first job's alone", len(all))
			}
			r.wantEnd(t, first.Job, scheduler.ResultInterrupted)
		})
	})

	t.Run("a resend while its job runs queues no follow-up", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			gate := make(chan struct{})
			first := r.start(t, keyed(api("scan", "source:a", "alice", payload{Gate: gate}), "k1"))
			synctest.Wait()
			s := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			if s.Job != first.Job || !s.Joined {
				t.Errorf("the resend = %+v, want the running job %s, joined", s, first.Job)
			}
			if live := r.ex.Live(); len(live) != 1 {
				t.Errorf("%d live jobs after the resend, want the running one alone", len(live))
			}
			close(gate)
			synctest.Wait()
			if ids := r.log.ids(); len(ids) != 1 || ids[0] != first.Job {
				t.Errorf("Run called for %v, want the first job once", ids)
			}
			if all := r.store.All(); len(all) != 1 {
				t.Errorf("%d records, want the first job's alone", len(all))
			}
		})
	})

	t.Run("a resend meeting a full queue answers the stored job", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}, MaxQueued: 1})
			gate := make(chan struct{})
			first := r.start(t, keyed(api("scan", "source:a", "alice", payload{Gate: gate}), "k1"))
			synctest.Wait()
			r.start(t, api("scan", "source:b", "bob", payload{Gate: gate}))
			s, err := r.ex.Start(t.Context(), keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			if err != nil || s.Job != first.Job || !s.Joined || !s.Replayed || s.Record.ID != first.Job {
				t.Errorf("the resend = %+v, %v; want the first job %s, joined and replayed, nil", s, err, first.Job)
			}
			if all := r.store.All(); len(all) != 2 {
				t.Errorf("%d records, want the first job's and bob's alone", len(all))
			}
			close(gate)
		})
	})

	t.Run("a resend answers its ended job while a timer job of its scope runs", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			first := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			r.wantEnd(t, first.Job, scheduler.ResultOK)
			gate := make(chan struct{})
			running := r.start(t, timer("scan", "source:a", payload{Gate: gate}))
			synctest.Wait()
			records := len(r.store.All())
			s := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			if s.Job != first.Job || !s.Joined || !s.Replayed || s.Record.ID != first.Job {
				t.Errorf("the resend = %+v, want its stored job %s, joined and replayed, not the running %s", s, first.Job, running.Job)
			}
			if n := len(r.store.All()); n != records {
				t.Errorf("%d records after the resend, want %d", n, records)
			}
			close(gate)
		})
	})

	t.Run("a resend while its job is queued answers its position", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			gate := make(chan struct{})
			r.start(t, api("scan", "source:a", "bob", payload{Gate: gate}))
			synctest.Wait()
			r.start(t, api("scan", "source:c", "bob", payload{}))
			first := r.start(t, keyed(api("scan", "source:b", "alice", payload{}), "k1"))
			s := r.start(t, keyed(api("scan", "source:b", "alice", payload{}), "k1"))
			if want := (startedView{Job: first.Job, Position: first.Position, Joined: true, Replayed: true}); first.Position == 0 || answerOf(s) != want {
				t.Errorf("the resend = %+v after a start queued at %d, want %+v", answerOf(s), first.Position, want)
			}
			close(gate)
		})
	})

	t.Run("a failed key read answers ErrStoreUnavailable and writes nothing", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			r.store.Fail(memstore.OpByKey, errors.New("disk read"))
			if s, err := r.ex.Start(t.Context(), keyed(api("scan", "source:a", "alice", payload{}), "k1")); !errors.Is(err, scheduler.ErrStoreUnavailable) {
				t.Errorf("Start over a failed key read = (%+v, %v), want ErrStoreUnavailable", s, err)
			}
			if n := r.store.Count(memstore.OpInsert); n != 0 {
				t.Errorf("%d inserts after a failed key read, want none", n)
			}
		})
	})

	t.Run("a start under another key runs its own job", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			first := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			s := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k2"))
			synctest.Wait()
			if s.Job == first.Job || s.Joined {
				t.Errorf("a start under k2 = %+v, want a job of its own", s)
			}
			if ids := r.log.ids(); len(ids) != 2 {
				t.Errorf("Run called for %v, want both jobs", ids)
			}
		})
	})
}

func TestKeyReplayRefusesAnotherRequest(t *testing.T) {
	other := [32]byte{2}
	// mismatch wants Start of j refused ErrKeyMismatch with no record written.
	mismatch := func(t *testing.T, r *rig, j scheduler.Job[payload]) {
		t.Helper()
		records, inserts := len(r.store.All()), r.store.Count(memstore.OpInsert)
		s, err := r.ex.Start(t.Context(), j)
		if !errors.Is(err, scheduler.ErrKeyMismatch) || s.Job != "" || s.Joined || s.Replayed {
			t.Errorf("a start under a held key for another request = (%+v, %v), want ErrKeyMismatch and no job", answerOf(s), err)
		}
		if n := len(r.store.All()); n != records {
			t.Errorf("%d records after the refused start, want %d", n, records)
		}
		if n := r.store.Count(memstore.OpInsert) - inserts; n > 1 {
			t.Errorf("%d inserts by the refused start, want at most the one the store answered from its key", n)
		}
	}
	// staleRig is a rig whose store's ByKey misses every key, so Insert's
	// own lookup answers the held record.
	staleRig := func(t *testing.T, maxQueued int) *rig {
		t.Helper()
		store := memstore.New()
		return (&rig{store: store, log: &runLog{}}).open(t, scheduler.Config[payload]{
			Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}, Records: staleKeys{store}, MaxQueued: maxQueued,
		})
	}

	t.Run("a stored key answers ErrKeyMismatch before a job of its scope", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			first := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			r.wantEnd(t, first.Job, scheduler.ResultOK)
			gate := make(chan struct{})
			r.start(t, timer("scan", "source:a", payload{Gate: gate}))
			synctest.Wait()
			mismatch(t, r, keyedFor(api("scan", "source:a", "alice", payload{}), "k1", other))
			close(gate)
			synctest.Wait()
			if ids := r.log.ids(); len(ids) != 2 {
				t.Errorf("Run called for %v, want the first job and the timer job alone", ids)
			}
		})
	})

	t.Run("a key Insert answers for another request answers ErrKeyMismatch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := staleRig(t, 0)
			first := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			r.wantEnd(t, first.Job, scheduler.ResultOK)
			mismatch(t, r, keyedFor(api("scan", "source:a", "alice", payload{}), "k1", other))
			synctest.Wait()
			if live := r.ex.Live(); len(live) != 0 {
				t.Errorf("%d live jobs after the refused start, want none", len(live))
			}
			if ids := r.log.ids(); len(ids) != 1 {
				t.Errorf("Run called for %v, want the first job alone", ids)
			}
		})
	})

	t.Run("a key Insert answers past a full queue for another request answers ErrKeyMismatch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := staleRig(t, 1)
			first := r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			r.wantEnd(t, first.Job, scheduler.ResultOK)
			gate := make(chan struct{})
			r.start(t, api("scan", "source:b", "bob", payload{Gate: gate}))
			synctest.Wait()
			r.start(t, api("scan", "source:c", "bob", payload{}))
			mismatch(t, r, keyedFor(api("scan", "source:a", "alice", payload{}), "k1", other))
			close(gate)
		})
	})

	t.Run("a resend joining its running job for another request answers ErrKeyMismatch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := staleRig(t, 0)
			gate := make(chan struct{})
			first := r.start(t, keyed(api("scan", "source:a", "alice", payload{Gate: gate}), "k1"))
			synctest.Wait()
			mismatch(t, r, keyedFor(api("scan", "source:a", "alice", payload{}), "k1", other))
			if _, ok := r.ex.Live()[first.Job]; !ok || len(r.ex.Live()) != 1 {
				t.Errorf("live jobs %v after the refused start, want the first job alone", r.ex.Live())
			}
			close(gate)
			synctest.Wait()
			if ids := r.log.ids(); len(ids) != 1 {
				t.Errorf("Run called for %v, want the first job alone", ids)
			}
		})
	})

	t.Run("a Hold(all) answers ErrQueueFull before the key", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}})
			r.start(t, keyed(api("scan", "source:a", "alice", payload{}), "k1"))
			synctest.Wait()
			resume, err := r.ex.Hold(t.Context(), true)
			if err != nil {
				t.Fatalf("Hold(all) = %v, want nil", err)
			}
			defer resume()
			if _, err := r.ex.Start(t.Context(), keyedFor(api("scan", "source:a", "alice", payload{}), "k1", other)); !errors.Is(err, scheduler.ErrQueueFull) {
				t.Errorf("a start under a held key for another request in a Hold(all) = %v, want ErrQueueFull", err)
			}
		})
	})
}
