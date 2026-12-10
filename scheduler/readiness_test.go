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

// windowed is a kind that keeps records with a one-hour Fresh window.
func windowed() scheduler.KindSpec[payload] {
	k := spec("refresh", "")
	k.Fresh = func(string) time.Duration { return time.Hour }
	return k
}

// unkept is a kind with neither a Fresh window nor records.
func unkept() scheduler.KindSpec[payload] {
	return scheduler.KindSpec[payload]{Kind: "ping"}
}

// endedBefore runs one refresh job to its ok end on base's store, stops that
// executor, and lets ago pass; it answers the job's end.
func endedBefore(t *testing.T, base *rig, ago time.Duration) time.Time {
	t.Helper()
	before, stop := base.openUntil(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed()}})
	ran := before.start(t, api("refresh", "", "alice", payload{}))
	synctest.Wait()
	ended := before.rec(t, ran.Job).EndedAt
	stop()
	time.Sleep(ago)
	return ended
}

// gatedInsert holds its first Insert, closing entered, until release closes,
// and then fails it.
type gatedInsert struct {
	*pausedEnds
	entered, release chan struct{}
}

func (g *gatedInsert) Insert(ctx context.Context, rec scheduler.Record, key *scheduler.Key) (scheduler.Record, bool, error) {
	if entered := g.entered; entered != nil {
		g.entered = nil
		close(entered)
		<-g.release
		return scheduler.Record{}, false, errors.New("store down")
	}
	return g.Store.Insert(ctx, rec, key)
}

// pending fails the test when a, an async Start's answer, has arrived.
func pending(t *testing.T, a <-chan answer, why string) {
	t.Helper()
	synctest.Wait()
	select {
	case got := <-a:
		t.Fatalf("Start answered (%+v, %v) %s, want it waiting", got.s, got.err, why)
	default:
	}
}

// heldResume holds r's executor and resumes it on its own goroutine with
// store's LastEnds read paused; release lets the read answer and resumed
// closes once the resume returned.
func heldResume(t *testing.T, r *rig, store *pausedEnds) (release chan<- struct{}, resumed <-chan struct{}) {
	t.Helper()
	resume, err := r.ex.Hold(t.Context(), true)
	if err != nil {
		t.Fatalf("Hold(all) = %v, want nil", err)
	}
	release = store.pause()
	done := make(chan struct{})
	go func() {
		defer close(done)
		resume()
	}()
	synctest.Wait()
	return release, done
}

// failedResume holds r's executor and resumes it while base's LastEnds read
// fails, then lets that read answer again, so the resume's first retry, a
// minute on, answers.
func failedResume(t *testing.T, r, base *rig) {
	t.Helper()
	resume, err := r.ex.Hold(t.Context(), true)
	if err != nil {
		t.Fatalf("Hold(all) = %v, want nil", err)
	}
	base.store.Fail(memstore.OpLastEnds, errors.New("store down"))
	resume()
	base.store.Fail(memstore.OpLastEnds, nil)
}

// A start whose answer depends on a Fresh window or on records waits, within
// its context, for the LastEnds read of Run or of the last resume (app jobs
// rule 1.5), and answers ErrStoreUnavailable while that read fails.
func TestStartWaitsForTheLastEnds(t *testing.T) {
	t.Run("a start waits for Run's read and answers the window it restores", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			ended := endedBefore(t, base, 10*time.Minute)
			store := &pausedEnds{Store: base.store}
			release := store.pause()
			r := base.open(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed()}, Records: store})
			got := startAsync(t.Context(), r.ex, api("refresh", "", "bob", payload{}))
			pending(t, got, "before Run's read answered")
			records := len(base.store.All())
			close(release)
			a := <-got
			var recent *scheduler.RecentError
			if !errors.As(a.err, &recent) || !recent.Until.Equal(ended.Add(time.Hour)) {
				t.Fatalf("Start after the read = (%+v, %v), want *RecentError until %v: the stored end plus the window", a.s, a.err, ended.Add(time.Hour))
			}
			if n := len(base.store.All()); n != records {
				t.Errorf("%d records after the refused start, want %d: it writes none", n, records)
			}
		})
	})

	t.Run("a start while Run's read fails answers ErrStoreUnavailable at once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			base.store.Fail(memstore.OpLastEnds, errors.New("store down"))
			r := base.open(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed()}})
			synctest.Wait()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			began := time.Now()
			s, err := r.ex.Start(ctx, api("refresh", "", "bob", payload{}))
			if !errors.Is(err, scheduler.ErrStoreUnavailable) || time.Since(began) != 0 {
				t.Errorf("Start while the read fails = (%+v, %v) after %v, want ErrStoreUnavailable at once", s, err, time.Since(began))
			}
			if n := len(base.store.All()); n != 0 {
				t.Errorf("%d records after the refused start, want 0", n)
			}
			base.store.Fail(memstore.OpLastEnds, nil)
			time.Sleep(time.Minute) // the first retry
			synctest.Wait()
			if _, err := r.ex.Start(t.Context(), api("refresh", "", "bob", payload{})); err != nil {
				t.Errorf("Start after the retry answered = %v, want a job", err)
			}
		})
	})

	t.Run("a start while a resume's read fails answers ErrStoreUnavailable at once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			r := base.open(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed()}})
			synctest.Wait()
			failedResume(t, r, base)
			began := time.Now()
			s, err := r.ex.Start(t.Context(), api("refresh", "", "bob", payload{}))
			if !errors.Is(err, scheduler.ErrStoreUnavailable) || time.Since(began) != 0 {
				t.Errorf("Start while the resume's read fails = (%+v, %v) after %v, want ErrStoreUnavailable at once", s, err, time.Since(began))
			}
			time.Sleep(time.Minute) // the resume's first retry
			synctest.Wait()
			if _, err := r.ex.Start(t.Context(), api("refresh", "", "bob", payload{})); err != nil {
				t.Errorf("Start after the resume's retry answered = %v, want a job", err)
			}
		})
	})

	t.Run("a waiting start answers ErrStoreUnavailable once Run's read fails", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			base.store.Fail(memstore.OpLastEnds, errors.New("store down"))
			store := &pausedEnds{Store: base.store}
			release := store.pause()
			r := base.open(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed()}, Records: store})
			got := startAsync(t.Context(), r.ex, api("refresh", "", "bob", payload{}))
			pending(t, got, "before Run's read answered")
			close(release)
			synctest.Wait()
			select {
			case a := <-got:
				if !errors.Is(a.err, scheduler.ErrStoreUnavailable) {
					t.Errorf("the waiting Start once the read failed = (%+v, %v), want ErrStoreUnavailable", a.s, a.err)
				}
			default:
				t.Error("the waiting Start had not answered once the read failed, want ErrStoreUnavailable at once")
			}
		})
	})

	t.Run("a waiting start answers ErrStoreUnavailable once a resume's read fails", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			store := &pausedEnds{Store: base.store}
			r := base.open(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed()}, Records: store})
			synctest.Wait()
			base.store.Fail(memstore.OpLastEnds, errors.New("store down"))
			release, resumed := heldResume(t, r, store)
			got := startAsync(t.Context(), r.ex, api("refresh", "", "bob", payload{}))
			pending(t, got, "before the resume's read answered")
			close(release)
			<-resumed
			synctest.Wait()
			select {
			case a := <-got:
				if !errors.Is(a.err, scheduler.ErrStoreUnavailable) {
					t.Errorf("the waiting Start once the resume's read failed = (%+v, %v), want ErrStoreUnavailable", a.s, a.err)
				}
			default:
				t.Error("the waiting Start had not answered once the resume's read failed, want ErrStoreUnavailable at once")
			}
		})
	})

	t.Run("a start waits for a resume's read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			store := &pausedEnds{Store: base.store}
			r := base.open(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed()}, Records: store})
			r.start(t, api("refresh", "", "alice", payload{}))
			synctest.Wait()
			resume, err := r.ex.Hold(t.Context(), true)
			if err != nil {
				t.Fatalf("Hold(all) = %v, want nil", err)
			}
			// The store was replaced during the hold by one with no end, so
			// the window the executor held before it no longer applies.
			store.Store = memstore.New()
			release := store.pause()
			resumed := make(chan struct{})
			go func() {
				defer close(resumed)
				resume()
			}()
			synctest.Wait()
			got := startAsync(t.Context(), r.ex, api("refresh", "", "bob", payload{}))
			pending(t, got, "before the resume's read answered")
			close(release)
			<-resumed
			if a := <-got; a.err != nil || a.s.Joined {
				t.Errorf("Start after the resume's read = (%+v, %v), want a new job: the read restored no window", a.s, a.err)
			}
		})
	})

	t.Run("a start admitting through a hold and resume waits for the resume's read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			store := &pausedEnds{Store: base.store}
			k := grab(done)
			k.Fresh = func(string) time.Duration { return time.Hour }
			k.Items = func(p payload) int {
				if p.Gate != nil {
					<-p.Gate
				}
				return p.N
			}
			r := base.open(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{k}, Records: store})
			r.start(t, api("grab", "", "alice", payload{N: 1}))
			synctest.Wait()
			gate := make(chan struct{})
			got := startAsync(t.Context(), r.ex, api("grab", "", "bob", payload{N: 1, Gate: gate}))
			synctest.Wait() // bob's Start is inside Items, past the first readiness check
			resume, err := r.ex.Hold(t.Context(), true)
			if err != nil {
				t.Fatalf("Hold(all) = %v, want nil", err)
			}
			// The store was replaced during the hold by one with no end, so
			// alice's window no longer applies once the resume's read answers.
			store.Store = memstore.New()
			release := store.pause()
			resumed := make(chan struct{})
			go func() {
				defer close(resumed)
				resume()
			}()
			synctest.Wait()
			close(gate)
			synctest.Wait()
			select {
			case a := <-got:
				t.Errorf("Start answered (%+v, %v) before the resume's read answered, want it waiting", a.s, a.err)
				close(release)
				return
			default:
			}
			close(release)
			<-resumed
			if a := <-got; a.err != nil || a.s.Joined {
				t.Errorf("Start after the resume's read = (%+v, %v), want a new job: the read restored no window", a.s, a.err)
			}
		})
	})

	t.Run("a start joining a record being written through a hold and resume waits for the resume's read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			other := &rig{store: memstore.New(), log: &runLog{}}
			ended := endedBefore(t, other, 10*time.Minute)
			base := &rig{store: memstore.New(), log: &runLog{}}
			store := &pausedEnds{Store: base.store}
			entered := make(chan struct{})
			g := &gatedInsert{pausedEnds: store, entered: entered, release: make(chan struct{})}
			r := base.open(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed()}, Records: g})
			synctest.Wait()
			startAsync(t.Context(), r.ex, api("refresh", "", "alice", payload{}))
			<-entered
			got := startAsync(t.Context(), r.ex, api("refresh", "", "bob", payload{}))
			synctest.Wait() // bob's Start waits for alice's record, whose write fails
			h := <-holdAsync(t.Context(), r.ex)
			if h.err != nil {
				t.Fatalf("Hold(all) = %v, want nil", h.err)
			}
			// The store was replaced during the hold by one whose end opens a
			// window the executor did not hold before it.
			store.Store = other.store
			release := store.pause()
			resumed := make(chan struct{})
			go func() {
				defer close(resumed)
				h.resume()
			}()
			synctest.Wait()
			close(g.release)
			synctest.Wait()
			select {
			case a := <-got:
				t.Errorf("Start answered (%+v, %v) before the resume's read answered, want it waiting", a.s, a.err)
				close(release)
				return
			default:
			}
			close(release)
			<-resumed
			a := <-got
			var recent *scheduler.RecentError
			if !errors.As(a.err, &recent) || !recent.Until.Equal(ended.Add(time.Hour)) {
				t.Errorf("Start after the resume's read = (%+v, %v), want *RecentError until %v: the stored end plus the window", a.s, a.err, ended.Add(time.Hour))
			}
		})
	})

	t.Run("a kind with neither Fresh nor records is not held", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			store := &pausedEnds{Store: base.store}
			release := store.pause()
			defer close(release)
			r := base.open(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed(), unkept()}, Records: store})
			began := time.Now()
			s, err := r.ex.Start(t.Context(), api("ping", "", "bob", payload{}))
			if err != nil || s.Joined || s.Job == "" || time.Since(began) != 0 {
				t.Errorf("Start(ping) while the read is in flight = (%+v, %v) after %v, want a new job at once", s, err, time.Since(began))
			}
		})
	})

	t.Run("a start waiting when a hold opens answers ErrQueueFull", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			store := &pausedEnds{Store: base.store}
			release := store.pause()
			defer close(release)
			r := base.open(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed()}, Records: store})
			got := startAsync(t.Context(), r.ex, api("refresh", "", "bob", payload{}))
			pending(t, got, "before Run's read answered")
			resume, err := r.ex.Hold(t.Context(), true)
			if err != nil {
				t.Fatalf("Hold(all) = %v, want nil", err)
			}
			defer resume()
			synctest.Wait()
			select {
			case a := <-got:
				if !errors.Is(a.err, scheduler.ErrQueueFull) {
					t.Errorf("the waiting Start after Hold(all) = (%+v, %v), want ErrQueueFull", a.s, a.err)
				}
			default:
				t.Error("the waiting Start had not answered after Hold(all), want ErrQueueFull")
			}
		})
	})

	t.Run("a start waiting when Run ends answers ErrQueueFull", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			store := &pausedEnds{Store: base.store}
			r, stop := base.openUntil(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed()}, Records: store})
			synctest.Wait()
			release, resumed := heldResume(t, r, store)
			got := startAsync(t.Context(), r.ex, api("refresh", "", "bob", payload{}))
			pending(t, got, "before the resume's read answered")
			stop()
			synctest.Wait()
			select {
			case a := <-got:
				if !errors.Is(a.err, scheduler.ErrQueueFull) {
					t.Errorf("the waiting Start after shutdown = (%+v, %v), want ErrQueueFull", a.s, a.err)
				}
			default:
				t.Error("the waiting Start had not answered after shutdown, want ErrQueueFull")
			}
			close(release)
			<-resumed
		})
	})

	t.Run("a start waiting answers its context's end", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			store := &pausedEnds{Store: base.store}
			release := store.pause()
			defer close(release)
			r := base.open(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{windowed()}, Records: store})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			began := time.Now()
			s, err := r.ex.Start(ctx, api("refresh", "", "bob", payload{}))
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != time.Second {
				t.Errorf("Start while the read is in flight = (%+v, %v) after %v, want DeadlineExceeded after 1s", s, err, time.Since(began))
			}
			if n := len(base.store.All()); n != 0 {
				t.Errorf("%d records after the start's context ended, want 0", n)
			}
		})
	})
}

// Run runs no job, of any kind, before the LastEnds read of its start or of
// the last resume answers.
func TestRunDispatchesNothingBeforeTheRead(t *testing.T) {
	kinds := []scheduler.KindSpec[payload]{unkept()}

	t.Run("a job admitted before Run's read runs after it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			store := &pausedEnds{Store: base.store}
			release := store.pause()
			r := base.open(t, scheduler.Config[payload]{Kinds: kinds, Records: store})
			s := r.start(t, api("ping", "", "bob", payload{}))
			synctest.Wait()
			if r.log.ran(s.Job) {
				t.Fatal("the job ran before Run's read answered, want it queued")
			}
			close(release)
			synctest.Wait()
			if !r.log.ran(s.Job) {
				t.Error("the job did not run once Run's read answered")
			}
		})
	})

	t.Run("a job admitted while Run's read fails runs after a retry answers", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			base.store.Fail(memstore.OpLastEnds, errors.New("store down"))
			r := base.open(t, scheduler.Config[payload]{Kinds: kinds})
			synctest.Wait()
			s := r.start(t, api("ping", "", "bob", payload{}))
			base.store.Fail(memstore.OpLastEnds, nil)
			time.Sleep(time.Minute - time.Second)
			synctest.Wait()
			if r.log.ran(s.Job) {
				t.Fatal("the job ran before the 1-minute retry answered, want it queued")
			}
			time.Sleep(time.Second)
			synctest.Wait()
			if !r.log.ran(s.Job) {
				t.Error("the job did not run once the retry answered")
			}
		})
	})

	t.Run("a job admitted while a resume's read fails runs after a retry answers", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			r := base.open(t, scheduler.Config[payload]{Kinds: kinds})
			synctest.Wait()
			failedResume(t, r, base)
			s := r.start(t, api("ping", "", "bob", payload{}))
			time.Sleep(time.Minute - time.Second)
			synctest.Wait()
			if r.log.ran(s.Job) {
				t.Fatal("the job ran before the resume's 1-minute retry answered, want it queued")
			}
			time.Sleep(time.Second)
			synctest.Wait()
			if !r.log.ran(s.Job) {
				t.Error("the job did not run once the resume's retry answered")
			}
		})
	})

	t.Run("a job admitted during a resume's read runs after it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := &rig{store: memstore.New(), log: &runLog{}}
			store := &pausedEnds{Store: base.store}
			r := base.open(t, scheduler.Config[payload]{Kinds: kinds, Records: store})
			synctest.Wait()
			release, resumed := heldResume(t, r, store)
			s := r.start(t, api("ping", "", "bob", payload{}))
			synctest.Wait()
			if r.log.ran(s.Job) {
				t.Fatal("the job ran before the resume's read answered, want it queued")
			}
			close(release)
			<-resumed
			synctest.Wait()
			if !r.log.ran(s.Job) {
				t.Error("the job did not run once the resume's read answered")
			}
		})
	})
}
