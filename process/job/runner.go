// Package job runs an app's background jobs: one after another in a lane,
// never twice for the same target, started by hand or by time, with progress,
// cancel and a short history that survives a restart.
package job

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/core/slogx"
)

// Second is what a second start of a kind and target does while the first
// waits or runs.
type Second int

// The answers to a second start.
const (
	Join   Second = iota // it becomes the same job, unless that one is saving already
	Wait                 // it runs once the first has ended
	Refuse               // ErrRunning
)

// Kind is one sort of job an app has.
type Kind struct {
	// Work does the job. It returns nil, Miss, Fail or any other error, and
	// must return soon once ctx ends.
	Work func(ctx context.Context, r *Run) error
	// Lane names the row the job stands in: jobs of one lane run one after
	// another, lanes beside each other. Nil is a lane per kind.
	Lane func(target string) string
	// Settle says what became of a job the app left unfinished, when the work
	// is something outside the store, such as a file: Done if it is complete.
	// New calls it once for each before anything runs. Nil, an error or a
	// state that is no end is Interrupted.
	Settle func(ctx context.Context, rec Job) (s JobState, code string, err error)
	// Targets gives the targets Cadence starts; nil is the one target "".
	Targets func() []string
	Name    string
	Cadence Cadence
	Second  Second
	Limit   time.Duration // the longest it may run, then ctx.Err() is DeadlineExceeded, see OK; 0 is no limit
	Keep    int           // how many ended jobs are kept; 0 is 20
}

// Config is what a Runner is built from.
type Config struct {
	Store Store // nil keeps the records in memory
	// Changed is called with a job's ID and kind when it changes: at each new
	// state at once, for progress at most once a second. It must not block.
	Changed func(id, kind string)
	Log     *slog.Logger // nil is slog.Default()
	Kinds   []Kind
	Waiting int           // how many jobs may wait in one lane; 0 is 16
	Grace   time.Duration // how long Run waits for the work when it stops; 0 is 8 s
}

// Runner runs the jobs of one app. Its methods are safe for concurrent use.
type Runner struct {
	cfg   Config
	kinds map[string]*Kind
	wake  chan struct{} // the timed starts are to be worked out again
	idle  sync.WaitGroup
	stop  context.CancelCauseFunc
	ctx   context.Context //nolint:containedctx // every job's context comes from it
	last  map[[2]string]Job
	ended map[string][]Job // by kind, newest first
	live  []*live          // waiting and running, in the order asked
	gone  []string         // records the store is to delete with its next save
	owed  []Job            // ends the store did not take
	disk  sync.Mutex       // held over a write of an end, never together with mu
	mu    sync.Mutex
	again bool // a second try for owed is on its way
	open  bool // Run has begun
	shut  bool
}

type live struct {
	input  any
	cancel context.CancelCauseFunc
	saved  chan struct{} // closed once the store has the record, or refused it
	over   chan struct{} // closed once the job has ended
	refuse error         // why the store refused it; read after saved
	end    *Job          // the end the work saved itself
	told   time.Time     // when Changed last heard of its progress
	timer  *time.Timer   // the progress call to come
	kind   *Kind
	lane   string
	rec    Job
	ready  bool // the store has it, so it may run
	stuck  bool // it goes on although its Limit is long over
}

// New builds a Runner and reads the store. A job the last run of the app left
// unfinished ends as its kind settles it, else as Interrupted. Nothing runs
// before Run.
func New(ctx context.Context, cfg Config) (*Runner, error) {
	cfg.Log = cmp.Or(cfg.Log, slog.Default())
	cfg.Waiting = cmp.Or(cfg.Waiting, 16)
	cfg.Grace = cmp.Or(cfg.Grace, 8*time.Second)
	r := &Runner{cfg: cfg, kinds: map[string]*Kind{}, wake: make(chan struct{}, 1), last: map[[2]string]Job{}, ended: map[string][]Job{}}
	r.ctx, r.stop = context.WithCancelCause(context.WithoutCancel(ctx))
	for _, k := range cfg.Kinds {
		if k.Name == "" || k.Work == nil || r.kinds[k.Name] != nil {
			return nil, fmt.Errorf("job: the kind %q has no name or no work, or stands twice", k.Name)
		}
		k.Keep = cmp.Or(k.Keep, 20)
		r.kinds[k.Name] = &k
	}
	if cfg.Store == nil {
		return r, nil
	}
	kept, err := cfg.Store.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("job: reading the kept jobs: %w", err)
	}
	for i := range kept {
		rec := &kept[i]
		if !rec.State.Ended() {
			r.left(ctx, rec)
			if err := cfg.Store.Save(ctx, *rec, nil); err != nil {
				return nil, fmt.Errorf("job: ending a job the app left unfinished: %w", err)
			}
		}
	}
	slices.SortFunc(kept, func(a, b Job) int { return a.Ended.Compare(b.Ended) })
	for _, rec := range kept {
		r.keepLocked(rec)
	}
	return r, nil
}

// left gives a job the last run of the app left unfinished its end.
func (r *Runner) left(ctx context.Context, rec *Job) {
	state, code := Interrupted, ""
	if k := r.kinds[rec.Kind]; k != nil && k.Settle != nil {
		s, c, err := k.Settle(ctx, *rec)
		switch {
		case err != nil:
			r.cfg.Log.Error("what became of an unfinished job is not known", "job", rec.ID, "kind", rec.Kind, "error", err)
		case s != "" && s.Ended():
			state, code = s, c
		}
	}
	rec.State, rec.Code, rec.Ended = state, code, now()
}

// keepLocked files an ended job and lets go of what its kind keeps no longer.
func (r *Runner) keepLocked(rec Job) {
	keep, timed := 20, false
	if k := r.kinds[rec.Kind]; k != nil {
		keep = k.Keep
		timed = k.Cadence.timed()
	}
	if timed {
		r.last[[2]string{rec.Kind, rec.Target}] = rec
	}
	n := 0
	r.ended[rec.Kind] = slices.DeleteFunc(slices.Insert(r.ended[rec.Kind], 0, rec), func(old Job) bool {
		// The last one of a timed target stays: the next start counts from it.
		n++
		if n <= keep || timed && r.last[[2]string{old.Kind, old.Target}].ID == old.ID {
			return false
		}
		if r.cfg.Store != nil {
			r.gone = append(r.gone, old.ID)
		}
		return true
	})
}

// endLocked gives l its end; false when it has one already.
func (r *Runner) endLocked(l *live, s JobState, code string) bool {
	if l.rec.State.Ended() {
		return false
	}
	l.rec.State, l.rec.Code, l.rec.Ended = s, code, now()
	r.keepLocked(l.rec)
	return true
}

// settle stores the end endLocked gave l and then lets the next job of its
// lane begin, so no job runs before the end of the one before it is kept.
func (r *Runner) settle(l *live, stored bool) {
	r.mu.Lock()
	rec := l.rec
	if l.timer != nil {
		l.timer.Stop()
	}
	r.mu.Unlock()
	r.write(rec, stored)
	r.mu.Lock()
	r.live = slices.DeleteFunc(r.live, func(o *live) bool { return o == l })
	r.pumpLocked()
	r.mu.Unlock()
	close(l.over)
	r.tell(rec)
	r.rearm()
}

// now is the time a record carries: UTC, and no finer than a person reads.
func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

// storeTime is the longest a job waits for one write of its record.
const storeTime = 10 * time.Second

// retryTime is how long an end waits that the store did not take.
const retryTime = time.Minute

// write stores an end, unless the work did, and deletes what is kept no
// longer.
func (r *Runner) write(rec Job, stored bool) {
	if r.cfg.Store == nil {
		return
	}
	r.mu.Lock()
	if !stored || r.gone != nil {
		r.owed = append(r.owed, rec)
	}
	r.mu.Unlock()
	r.flush()
}

// flush writes the ends the store does not have yet.
func (r *Runner) flush() {
	r.disk.Lock()
	defer r.disk.Unlock()
	r.mu.Lock()
	ends, gone := r.owed, r.gone
	r.owed, r.gone = nil, nil
	r.mu.Unlock()
	for i, end := range ends {
		// The app may be stopping, so the store gets a context of its own.
		ctx, done := context.WithTimeout(context.WithoutCancel(r.ctx), storeTime)
		var drop []string
		if i == len(ends)-1 {
			drop = gone
		}
		err := r.cfg.Store.Save(ctx, end, drop)
		done()
		if err != nil {
			r.cfg.Log.Error("the end of a job was not stored; it is tried again in a minute", "job", end.ID, "kind", end.Kind, "state", end.State, "error", err)
			r.mu.Lock()
			r.owed, r.gone = append(slices.Clone(ends[i:]), r.owed...), append(gone, r.gone...)
			if !r.shut && !r.again {
				r.again = true
				time.AfterFunc(retryTime, func() {
					r.mu.Lock()
					r.again = false
					shut := r.shut
					r.mu.Unlock()
					if !shut {
						r.flush()
					}
				})
			}
			r.mu.Unlock()
			return
		}
	}
}

// HowStarted is what Start did.
type HowStarted string

// What Start can do.
const (
	Started HowStarted = "started"
	Joined  HowStarted = "joined"
	Queued  HowStarted = "waits"
)

// Values lists what Start can do.
func (HowStarted) Values() []string { return []string{string(Started), string(Joined), string(Queued)} }

// Start asks for the job kind on target; by says who asks and input goes to
// the work, a joined job keeps the first one's. The job runs on after the
// caller's ctx ends.
func (r *Runner) Start(ctx context.Context, kind, target, by string, input any) (Job, HowStarted, error) {
	k := r.kinds[kind]
	if k == nil {
		return Job{}, "", ErrUnknownKind
	}
	lane := k.Name
	if k.Lane != nil {
		lane = k.Lane(target)
	}
	r.mu.Lock()
	if r.shut {
		r.mu.Unlock()
		return Job{}, "", ErrStopped
	}
	// Somebody may have started and ended it since it was found due.
	if at, ok := r.nextLocked(k, target); by == ByTime && (!ok || at.After(time.Now())) {
		r.mu.Unlock()
		return Job{}, "", ErrRunning
	}
	r.idle.Add(1) // Run waits for the write below
	defer r.idle.Done()
	same, err := r.findLocked(k, lane, target, by)
	if err != nil || same != nil {
		r.mu.Unlock()
		if err != nil {
			return Job{}, "", err
		}
		<-same.saved
		if same.refuse != nil {
			return Job{}, "", same.refuse
		}
		return r.record(same), Joined, nil
	}
	l := &live{kind: k, lane: lane, input: input, saved: make(chan struct{}), over: make(chan struct{})}
	l.rec = Job{ID: rand.Text(), Kind: kind, Target: target, Starter: by, By: []string{by}, State: Waiting, Asked: now()}
	r.live = append(r.live, l)
	rec := l.rec
	r.mu.Unlock()
	if r.cfg.Store != nil {
		save, done := context.WithTimeout(ctx, storeTime)
		err = r.cfg.Store.Save(save, rec, nil)
		done()
	}
	return r.admit(l, err)
}

// findLocked looks at the jobs that wait and run before a new one joins them:
// it returns the one the start becomes, or why it may not be.
func (r *Runner) findLocked(k *Kind, lane, target, by string) (same *live, err error) {
	waiting := 0
	for _, l := range r.live {
		if l.lane == lane && l.rec.State == Waiting {
			waiting++
		}
		if l.kind != k || l.rec.Target != target || l.rec.State == Stopping || l.rec.State.Ended() {
			continue
		}
		switch {
		case k.Second == Refuse, k.Second == Wait && by == ByTime:
			return nil, ErrRunning
		case k.Second == Join && l.rec.State != Saving:
			if !slices.Contains(l.rec.By, by) {
				l.rec.By = append(slices.Clone(l.rec.By), by)
			}
			return l, nil
		}
	}
	if waiting >= r.cfg.Waiting {
		return nil, ErrFull
	}
	return nil, nil //nolint:nilnil // neither one to join nor a reason against a new one
}

// admit lets l run once the store has it, and ends it if saved says that it
// has not.
func (r *Runner) admit(l *live, saved error) (Job, HowStarted, error) {
	r.mu.Lock()
	if saved != nil {
		l.refuse = fmt.Errorf("job: the store did not take it: %w", saved)
		r.live = slices.DeleteFunc(r.live, func(o *live) bool { return o == l })
		r.pumpLocked()
		close(l.saved)
		close(l.over)
		r.mu.Unlock()
		return Job{}, "", l.refuse
	}
	l.ready = true
	close(l.saved)
	if r.shut && r.endLocked(l, Interrupted, "") {
		r.mu.Unlock()
		r.settle(l, false)
		return Job{}, "", ErrStopped
	}
	r.pumpLocked()
	rec := l.rec
	r.mu.Unlock()
	r.changed(l)
	if rec.State == Waiting {
		return rec, Queued, nil
	}
	return rec, Started, nil
}

// pumpLocked runs the first ready job of every lane nothing runs in.
func (r *Runner) pumpLocked() {
	if r.shut || !r.open {
		return
	}
	busy := map[string]bool{}
	for _, l := range r.live {
		if l.rec.State != Waiting {
			busy[l.lane] = true
		}
	}
	for _, l := range r.live {
		if busy[l.lane] {
			continue
		}
		// A job the store has not answered for keeps its place in the lane.
		busy[l.lane] = true
		if !l.ready {
			continue
		}
		l.rec.State, l.rec.Started = Running, now()
		ctx, cancel := context.WithCancelCause(r.ctx)
		l.cancel = cancel
		r.idle.Go(func() { r.run(ctx, l) })
	}
}

// run does one job from its start to its kept record.
func (r *Runner) run(ctx context.Context, l *live) {
	defer l.cancel(nil)
	work := ctx
	if l.kind.Limit > 0 {
		var done context.CancelFunc
		work, done = context.WithTimeout(ctx, l.kind.Limit)
		defer done()
		defer time.AfterFunc(max(l.kind.Limit, l.kind.Limit+patience), func() { r.stuck(l) }).Stop()
	}
	r.changed(l)
	err := r.guarded(work, l)

	r.mu.Lock()
	stored := l.end != nil && err == nil
	state, code := verdict(ctx, work, err)
	if stored {
		state, code = l.end.State, l.end.Code
	}
	if !r.endLocked(l, state, code) {
		r.mu.Unlock() // Run gave up waiting for it and ended it
		return
	}
	if stored {
		l.rec = *l.end
	}
	rec := l.rec
	r.mu.Unlock()
	if rec.State == Failed || rec.State == Partly {
		r.cfg.Log.Warn("job ended "+string(rec.State), "job", rec.ID, "kind", rec.Kind, "target", rec.Target, "code", rec.Code, "error", err)
	}
	r.settle(l, stored)
}

// patience is how long after its Limit a job may take to end.
const patience = time.Minute

func (r *Runner) stuck(l *live) {
	r.mu.Lock()
	l.stuck = !l.rec.State.Ended()
	said, rec := l.stuck, l.rec
	r.mu.Unlock()
	if said {
		r.cfg.Log.Error("a job does not end although its time is over; nothing more of its lane starts until it does or the app is restarted", "job", rec.ID, "kind", rec.Kind, "target", rec.Target)
	}
}

// OK is false while a job goes on a minute after its Limit, as on a disk that
// does not answer. Only a restart ends that, so give it to a health.Check.
func (r *Runner) OK() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !slices.ContainsFunc(r.live, func(l *live) bool { return l.stuck })
}

// verdict is how a job ended whose work did not save its own end. Work that
// returns nil was done, also when a cancel or the time limit came meanwhile.
func verdict(ctx, work context.Context, err error) (s JobState, code string) {
	if err == nil {
		return Done, ""
	}
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, ErrCancelled):
		return Cancelled, ""
	case cause != nil:
		return Interrupted, ""
	case errors.Is(work.Err(), context.DeadlineExceeded):
		return Failed, CodeTimeLimit
	}
	if res, ok := errors.AsType[*endError](err); ok {
		return res.state, res.code
	}
	return Failed, CodeFailed
}

func (r *Runner) guarded(ctx context.Context, l *live) (err error) {
	defer func() {
		if v := recover(); v != nil {
			r.cfg.Log.ErrorContext(ctx, "a job crashed", "job", l.rec.ID, "kind", l.kind.Name, "panic", slogx.Panic(v))
			err = Fail(CodeCrashed, nil)
		}
	}()
	return l.kind.Work(ctx, &Run{r: r, l: l})
}

// Run starts the timed jobs until ctx ends. Then it takes no new ones, ends
// the waiting ones, tells the running ones to stop and waits Grace for them.
// Every job is kept as ended when it returns, if the store takes it. Without
// Run no job runs, and it can be called once.
func (r *Runner) Run(ctx context.Context) {
	r.mu.Lock()
	if r.open {
		r.mu.Unlock()
		panic("job: a second Run")
	}
	r.open = true
	r.pumpLocked()
	r.mu.Unlock()
	for {
		next := r.due(ctx)
		if next.IsZero() {
			next = time.Now().Add(24 * time.Hour)
		}
		t := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			t.Stop()
			r.close()
			return
		case <-r.wake:
			t.Stop()
		case <-t.C:
		}
	}
}

func (r *Runner) rearm() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// due starts what is due and gives the time of the next one, zero for none.
func (r *Runner) due(ctx context.Context) time.Time {
	var next time.Time
	for _, k := range r.kinds {
		for _, target := range r.targets(k) {
			at, ok := r.Next(k.Name, target)
			if ok && !at.After(time.Now()) {
				at, ok = r.byTime(ctx, k, target)
			}
			if ok && (next.IsZero() || at.Before(next)) {
				next = at
			}
		}
	}
	return next
}

// byTime starts a job that is due. If that fails it says when to try again.
func (r *Runner) byTime(ctx context.Context, k *Kind, target string) (again time.Time, failed bool) {
	_, _, err := r.Start(ctx, k.Name, target, ByTime, nil)
	if err == nil || errors.Is(err, ErrRunning) || errors.Is(err, ErrStopped) {
		return time.Time{}, false
	}
	r.cfg.Log.Warn("a timed job did not start; it is tried again in a minute", "kind", k.Name, "target", target, "error", err)
	return time.Now().Add(time.Minute), true
}

func (r *Runner) targets(k *Kind) []string {
	r.mu.Lock()
	timed := k.Cadence.timed()
	r.mu.Unlock()
	if !timed {
		return nil
	}
	if k.Targets == nil {
		return []string{""}
	}
	return k.Targets()
}

// SetCadence gives kind another timetable while the app runs, for one that is a
// setting; the zero Cadence ends the timed starts. A job that waits or runs is
// left alone. The next start counts from the last end, whoever started that
// one: if it is due by the new timetable, it starts at once.
func (r *Runner) SetCadence(kind string, c Cadence) error {
	r.mu.Lock()
	k := r.kinds[kind]
	if k == nil {
		r.mu.Unlock()
		return ErrUnknownKind
	}
	if c.timed() && !k.Cadence.timed() { // nobody kept count of the last ends meanwhile
		for _, rec := range slices.Backward(r.ended[kind]) {
			r.last[[2]string{kind, rec.Target}] = rec
		}
	}
	k.Cadence = c
	r.mu.Unlock()
	r.rearm()
	return nil
}

// PlannedJob is one planned start.
type PlannedJob struct {
	Kind   string    `json:"kind"`
	Target string    `json:"target,omitempty"`
	Next   time.Time `json:"next"`
}

// Schedule gives the next planned start of every timed kind and target that
// does not wait or run now, the soonest first.
func (r *Runner) Schedule() []PlannedJob {
	var all []PlannedJob
	for _, k := range r.kinds {
		for _, target := range r.targets(k) {
			if at, ok := r.Next(k.Name, target); ok {
				all = append(all, PlannedJob{k.Name, target, at.UTC()})
			}
		}
	}
	slices.SortFunc(all, func(a, b PlannedJob) int {
		return cmp.Or(a.Next.Compare(b.Next), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Target, b.Target))
	})
	return all
}

// Next is when the kind's Cadence starts target again; false when it never
// does or the job waits or runs now.
func (r *Runner) Next(kind, target string) (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := r.kinds[kind]
	if k == nil {
		return time.Time{}, false
	}
	return r.nextLocked(k, target)
}

func (r *Runner) nextLocked(k *Kind, target string) (time.Time, bool) {
	if !k.Cadence.timed() || slices.ContainsFunc(r.live, func(l *live) bool { return l.kind == k && l.rec.Target == target }) {
		return time.Time{}, false
	}
	last, ran := r.last[[2]string{k.Name, target}]
	if !ran {
		return time.Now(), true
	}
	// An end from a clock that stood in the future counts as now, once and for
	// all: else the job would wait until then, or be put off again each time.
	if last.Ended.After(time.Now()) {
		last.Ended = now()
		r.last[[2]string{k.Name, target}] = last
	}
	return k.Cadence.next(last.Ended, last.State == Done || last.State == Partly), true
}

func (r *Runner) close() {
	t := time.NewTimer(r.cfg.Grace)
	defer t.Stop()
	r.mu.Lock()
	r.shut = true
	var waiting []*live
	for _, l := range r.live {
		// One the store has not answered for is ended by its Start.
		if l.rec.State == Waiting && l.ready && r.endLocked(l, Interrupted, "") {
			waiting = append(waiting, l)
		}
	}
	r.mu.Unlock()
	r.stop(ErrStopped)
	for _, l := range waiting {
		r.settle(l, false)
	}
	done := make(chan struct{})
	go func() { r.idle.Wait(); close(done) }()
	select {
	case <-done:
		r.flush()
		return
	case <-t.C:
	}
	r.mu.Lock()
	var left []*live
	var stored []bool
	for _, l := range r.live {
		// One that writes its own end may still succeed: the store alone knows,
		// and the next start of the app reads it there.
		if l.ready && r.endLocked(l, Interrupted, "") {
			left, stored = append(left, l), append(stored, l.end != nil)
		}
	}
	r.mu.Unlock()
	for i, l := range left {
		r.cfg.Log.Warn("a job did not stop in time", "job", l.rec.ID, "kind", l.kind.Name)
		r.settle(l, stored[i])
	}
	r.flush()
}

// Cancel ends a job for everybody who asked for it: a waiting one at once, a
// running one as soon as its work returns.
func (r *Runner) Cancel(id string) error { return r.leave(id, "", true) }

// Leave takes by out of a job; the job is cancelled when nobody is left.
func (r *Runner) Leave(id, by string) error { return r.leave(id, by, false) }

func (r *Runner) leave(id, by string, all bool) error {
	r.mu.Lock()
	i := slices.IndexFunc(r.live, func(l *live) bool { return l.rec.ID == id })
	if i < 0 {
		r.mu.Unlock()
		if _, ok := r.Get(id); ok {
			return ErrEnded
		}
		return ErrUnknownJob
	}
	l := r.live[i]
	if !l.ready {
		// Its Start has not returned; once it has, it waits or runs.
		r.mu.Unlock()
		<-l.saved
		return r.leave(id, by, all)
	}
	switch {
	case l.rec.State.Ended():
		r.mu.Unlock()
		return ErrEnded
	case l.rec.State == Saving:
		r.mu.Unlock()
		return ErrTooLate
	}
	if !all {
		left := slices.DeleteFunc(slices.Clone(l.rec.By), func(b string) bool { return b == by && b != ByTime })
		if len(left) > 0 {
			l.rec.By = left
			r.mu.Unlock()
			r.changed(l)
			return nil
		}
	}
	if l.rec.State == Waiting {
		r.endLocked(l, Cancelled, "")
		r.idle.Add(1) // Run waits for the write below
		defer r.idle.Done()
		r.mu.Unlock()
		r.settle(l, false)
		return nil
	}
	l.rec.State = Stopping
	l.cancel(ErrCancelled)
	r.mu.Unlock()
	r.changed(l)
	return nil
}

// List gives every job: the waiting and running ones in the order asked, then
// the ended ones, the newest first.
func (r *Runner) List() []Job {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := make([]Job, 0, len(r.live))
	for _, l := range r.live {
		if !l.rec.State.Ended() {
			list = append(list, l.rec)
		}
	}
	n := len(list)
	for _, ended := range r.ended {
		list = append(list, ended...)
	}
	slices.SortStableFunc(list[n:], func(a, b Job) int { return b.Ended.Compare(a.Ended) })
	return list
}

// Get gives one job, false when it is not known or no longer kept.
func (r *Runner) Get(id string) (Job, bool) {
	list := r.List()
	i := slices.IndexFunc(list, func(rec Job) bool { return rec.ID == id })
	if i < 0 {
		return Job{}, false
	}
	return list[i], true
}

// Wait gives a job's record once it has ended.
func (r *Runner) Wait(ctx context.Context, id string) (Job, error) {
	r.mu.Lock()
	i := slices.IndexFunc(r.live, func(l *live) bool { return l.rec.ID == id })
	var l *live
	if i >= 0 {
		l = r.live[i]
	}
	r.mu.Unlock()
	if l != nil {
		select {
		case <-ctx.Done():
			return Job{}, ctx.Err()
		case <-l.over:
			return r.record(l), l.refuse
		}
	}
	rec, ok := r.Get(id)
	if !ok {
		return Job{}, ErrUnknownJob
	}
	return rec, nil
}

func (r *Runner) record(l *live) Job {
	r.mu.Lock()
	defer r.mu.Unlock()
	return l.rec
}

func (r *Runner) changed(l *live) {
	r.mu.Lock()
	rec := l.rec
	l.told = time.Now()
	r.mu.Unlock()
	r.tell(rec)
}

func (r *Runner) tell(rec Job) {
	if r.cfg.Changed != nil {
		r.cfg.Changed(rec.ID, rec.Kind)
	}
}

// Run is a running job as its work sees it. The zero Run belongs to no job and
// tells nobody, so that a test can call the work alone.
type Run struct {
	r *Runner
	l *live
}

// Job is the job as it stands.
func (w *Run) Job() Job {
	if w.l == nil {
		return Job{}
	}
	w.r.mu.Lock()
	defer w.r.mu.Unlock()
	return w.l.rec
}

// Input is what Start was given.
func (w *Run) Input() any {
	if w.l == nil {
		return nil
	}
	return w.l.input
}

// Progress says how many of how many are done; total 0 is "not known".
func (w *Run) Progress(done, total int) {
	w.note(func(rec *Job) { rec.Done, rec.Total = done, total })
}

// Phase names the part of the work that runs now, as a code word.
func (w *Run) Phase(code string) { w.note(func(rec *Job) { rec.Phase = code }) }

// progressEvery is how often Changed hears of a job's progress at most.
const progressEvery = time.Second

func (w *Run) note(change func(*Job)) {
	if w.l == nil {
		return
	}
	w.r.mu.Lock()
	change(&w.l.rec)
	rec, wait := w.l.rec, progressEvery-time.Since(w.l.told)
	if w.l.timer != nil { // the call to come tells this too
		w.r.mu.Unlock()
		return
	}
	if wait > 0 {
		w.l.timer = time.AfterFunc(wait, func() {
			w.r.mu.Lock()
			w.l.timer, w.l.told = nil, time.Now()
			w.r.mu.Unlock()
			w.r.tell(rec)
		})
		w.r.mu.Unlock()
		return
	}
	w.l.told = time.Now()
	w.r.mu.Unlock()
	w.r.tell(rec)
}

// Saving marks the point where a cancel no longer helps: call it before the
// save that makes the work count, and save with the context it gives, which
// neither a cancel nor the end of the app cuts off. It fails when the job was
// cancelled or stopped before; then return that error.
func (w *Run) Saving(ctx context.Context) (context.Context, error) {
	if w.l == nil {
		return context.WithoutCancel(ctx), context.Cause(ctx)
	}
	w.r.mu.Lock()
	if err := context.Cause(ctx); err != nil {
		w.r.mu.Unlock()
		return nil, err
	}
	w.l.rec.State = Saving
	w.r.mu.Unlock()
	w.r.changed(w.l)
	return context.WithoutCancel(ctx), nil
}

// End is the job's finished record, for work that keeps it in the same save
// as its result: put it into that save, then return nil. When the save fails,
// return its error, and the job ends as failed. s is Done or Partly.
func (w *Run) End(s JobState, code string) Job {
	if w.l == nil {
		return Job{State: s, Code: code, Ended: now()}
	}
	w.r.mu.Lock()
	defer w.r.mu.Unlock()
	rec := w.l.rec
	rec.State, rec.Code, rec.Ended = s, code, now()
	w.l.end = &rec
	return rec
}
