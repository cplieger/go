package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Start admits j, writing its record (a batch's: one queued line per item)
// before queueing it; a kind with Fresh or Kept first waits, within ctx, for
// the LastEnds read of Run or the last resume. The first that exists answers
// j instead (Joined): its Key's stored job (Replayed), its owner's held
// proposal, a queued job of its scope or covering it, a running or yielded
// one. A Hold(all) or shutdown during the write ends it interrupted. Errors:
// ErrKeyMismatch, *RecentError, ErrQueueFull, ErrStoreUnavailable (a failed
// write, or that read failing), ctx's error, ErrBatchSize, ErrUnknownKind, ErrScope.
func (e *Executor[P]) Start(ctx context.Context, j Job[P]) (Started, error) {
	spec, ok := e.kinds[j.Kind]
	switch {
	case !ok:
		return Started{}, ErrUnknownKind
	case !validScope(j.Scope):
		return Started{}, ErrScope
	}
	if err := e.restored(ctx, spec); err != nil {
		return Started{}, err
	}
	if s, ok, err := e.replay(ctx, spec, j.Key); ok || err != nil {
		return s, err
	}
	en, err := e.newJob(spec, j)
	if err != nil {
		return Started{}, err
	}
	s, from, placed, err := e.place(ctx, spec, en)
	switch placed {
	case placeRefused:
		defer e.wrote()
		return e.refuse(ctx, en)
	case placeAdmitted:
		defer e.wrote()
		return e.admit(ctx, en)
	case placeAnswered:
	}
	if from != nil {
		// Read with mu released: recMu is held across Records.Put.
		s.Record = from.record()
		if s.Record.Key.answers(j.Key, time.Now()) {
			// Reached when ByKey missed a key the store holds, as Insert's lookup covers.
			pos := s.Position
			if s, err = replayOf(&s.Record, j.Key); err == nil {
				s.Position = pos
			}
		}
	}
	return s, err
}

// restored waits, within ctx, until the executor has read the last ends when
// spec's answer depends on them (a Fresh window or records), and answers
// ErrStoreUnavailable while that read fails. It answers nil in a Hold(all)
// or after shutdown, which place then refuses.
func (e *Executor[P]) restored(ctx context.Context, spec *KindSpec[P]) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.restoredWaitLocked(ctx, spec)
}

// restoredWaitLocked is restored called holding mu; it releases mu while it
// waits and holds it again on return.
func (e *Executor[P]) restoredWaitLocked(ctx context.Context, spec *KindSpec[P]) error {
	for spec.restores() && e.holds == 0 && !e.closed && !e.restoredLocked() {
		if e.stale {
			return &Error{Class: ErrStoreUnavailable, Op: "read last ends"}
		}
		restore := e.restore
		e.mu.Unlock()
		select {
		case <-restore:
		case <-ctx.Done():
			e.mu.Lock()
			return ctx.Err()
		}
		e.mu.Lock()
	}
	return nil
}

// restores reports whether k's answer depends on the last ends read.
func (k *KindSpec[P]) restores() bool { return k.Fresh != nil || k.Kept != 0 }

// replayOf answers rec, the stored job of req's key, replayed, or
// ErrKeyMismatch unless rec's key carries req's Fingerprint.
func replayOf(rec *Record, req *Key) (Started, error) {
	if rec.Key == nil || rec.Key.Fingerprint != req.Fingerprint {
		return Started{}, ErrKeyMismatch
	}
	return Started{Record: *rec, Job: rec.ID, Joined: true, Replayed: true}, nil
}

// replay answers the stored job key names, false for none, a kind that keeps
// no records, or in a Hold(all) or after shutdown, which place refuses; a job
// stored for another request answers ErrKeyMismatch before any wait.
// Insert's own lookup still answers a key stored between this read and the
// write. A job still admitting is waited for, so its position is read.
func (e *Executor[P]) replay(ctx context.Context, spec *KindSpec[P], key *Key) (Started, bool, error) {
	if key == nil || spec.Kept == 0 {
		return Started{}, false, nil
	}
	rec, ok, err := e.byKey(ctx, key)
	switch {
	case err != nil:
		return Started{}, false, storeFault("read key", err)
	case !ok:
		return Started{}, false, nil
	}
	s, err := replayOf(&rec, key)
	if err != nil {
		return Started{}, false, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	q := e.findLocked(rec.ID)
	if q != nil && q.state == stateAdmitting {
		e.mu.Unlock()
		select {
		case <-q.admitted:
		case <-ctx.Done():
			e.mu.Lock()
			return Started{}, false, ctx.Err()
		}
		e.mu.Lock()
	}
	if q != nil && q.waiting() {
		s.Position = q.position()
	}
	return s, true, nil
}

// byKey reads key's record outside a Hold(all) and shutdown, counted as a
// write so a hold coming meanwhile waits for it; ok is false in one.
func (e *Executor[P]) byKey(ctx context.Context, key *Key) (rec Record, ok bool, err error) {
	e.mu.Lock()
	if e.holds > 0 || e.closed {
		e.mu.Unlock()
		return Record{}, false, nil
	}
	e.writeLocked()
	e.mu.Unlock()
	defer e.wrote()
	return e.records.ByKey(ctx, key.Credential, key.Row, key.Key)
}

// placement is what place did with a request.
type placement uint8

const (
	placeAnswered placement = iota // place's Started and error are Start's answer
	placeRefused                   // past a bound, its write counted: refuse ends it queue_full
	placeAdmitted                  // live, in the bounds and its write counted: admit writes it
)

// place answers en's request from a held proposal, a waiting or running job,
// a hold or a Fresh window, or counts its record write and places it; from
// is the job a join answered. mu is released by defer, since Fresh and Covers
// are called under it.
func (e *Executor[P]) place(ctx context.Context, spec *KindSpec[P], en *job[P]) (Started, recorder, placement, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s, from, err := e.matchRestoredLocked(ctx, spec, &en.j); from != nil || err != nil {
		return s, from, placeAnswered, err
	}
	if run, err := e.answerLocked(&en.j); run != nil || err != nil {
		if err != nil {
			return Started{}, nil, placeAnswered, err
		}
		return Started{Job: run.j.ID, Joined: true}, run, placeAnswered, nil
	}
	e.writeLocked()
	if e.fullLocked(&en.j) || e.proposalsFullLocked(spec, &en.j) {
		return Started{}, nil, placeRefused, nil
	}
	e.live = append(e.live, en)
	e.waitLocked(en)
	return Started{}, nil, placeAdmitted, nil
}

// matchRestoredLocked waits for the last ends again, as a Hold(all) and its
// resume can come while Start runs with mu released, then answers j as
// matchLocked does, or ErrQueueFull in a hold or after shutdown.
func (e *Executor[P]) matchRestoredLocked(ctx context.Context, spec *KindSpec[P], j *Job[P]) (Started, recorder, error) {
	for {
		if err := e.restoredWaitLocked(ctx, spec); err != nil {
			return Started{}, nil, err
		}
		if s, from, err := e.matchLocked(ctx, spec, j); from != nil || err != nil {
			return s, from, err
		}
		if e.holds > 0 || e.closed {
			return Started{}, nil, ErrQueueFull
		}
		// A resume may have begun while matchLocked waited with mu released.
		if !spec.restores() || e.restoredLocked() {
			return Started{}, nil, nil
		}
	}
}

// matchLocked answers j from its owner's held proposal or a waiting job,
// waiting out a match whose record is still being written; from is the job
// it joined, nil for none. It is called holding mu, releases it while it
// waits and holds it again on return.
func (e *Executor[P]) matchLocked(ctx context.Context, spec *KindSpec[P], j *Job[P]) (_ Started, from recorder, _ error) {
	for {
		if p := e.heldLocked(spec, j); p != nil {
			return Started{Job: p.job, Joined: true, JoinUntil: e.joinUntilLocked(p)}, p.src, nil
		}
		q, joined := e.joinLocked(j)
		if q == nil {
			return Started{}, nil, nil
		}
		if !joined {
			e.mu.Unlock()
			select {
			case <-q.admitted:
			case <-ctx.Done():
				e.mu.Lock()
				return Started{}, nil, ctx.Err()
			}
			e.mu.Lock()
			// It may have started meanwhile; j still came before its run, so
			// it joins as it would have while the job was queued.
			if !q.inserted || q.stopEnd != nil {
				continue
			}
		}
		return Started{Job: q.j.ID, Position: q.position(), Joined: true}, q, nil
	}
}

// admit writes the record of en, which holds its place in the bounds, and
// queues it. A CredentialEnded, a covering start, a Hold(all) or a shutdown
// during the write ends it instead.
func (e *Executor[P]) admit(ctx context.Context, en *job[P]) (Started, error) {
	answered := false
	defer func() {
		// A panic out of Records.Insert, which wrote nothing then.
		if !answered {
			e.drop(en)
		}
	}()
	rec, replayed, err := e.insert(ctx, en)
	answered = true
	switch {
	case err != nil:
		e.drop(en)
		return Started{}, err
	case replayed:
		e.drop(en)
		return replayOf(&rec, en.j.Key)
	}
	e.mu.Lock()
	if en.stopEnd == nil && (e.closed || e.holds > 0) {
		stop := End{Result: ResultInterrupted} // as the hold or shutdown ends a queued job
		en.stopEnd = &stop
	}
	if en.stopEnd != nil {
		// It stays live, so a Cancel finds it, until ended has written its end.
		e.unwaitLocked(en)
		en.state = stateEnded
		close(en.admitted)
		e.mu.Unlock()
		e.post(en, &Transition{Phase: PhaseQueued, At: en.rec.QueuedAt})
		e.ended(ctx, en, *en.stopEnd)
		return Started{Record: rec, Job: en.j.ID}, nil
	}
	en.state = stateQueued
	en.inserted = true
	if en.waits() {
		en.w = en.slot.join(tierOf(en.class))
	}
	s := Started{Record: rec, Job: en.j.ID, Position: en.position()}
	e.post(en, &Transition{Phase: PhaseQueued, At: en.rec.QueuedAt})
	e.wg.Add(1)
	go e.await(en)
	close(en.admitted)
	e.mu.Unlock()
	return s, nil
}

// drop takes an admitting job whose record was not written out of the live
// jobs and the bounds.
func (e *Executor[P]) drop(en *job[P]) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.unwaitLocked(en)
	en.state = stateEnded
	e.removeLocked(en)
	close(en.admitted)
}

// queueFull is the end of a request the queue refused after its record was
// written.
var queueFull = End{Result: ResultSkipped, Reasons: []Reason{{Code: ReasonQueueFull}}}

// newJob builds the admitting job of j with its queued record.
func (e *Executor[P]) newJob(spec *KindSpec[P], j Job[P]) (*job[P], error) {
	j.ID = ID(newID())
	en := &job[P]{
		spec:     spec,
		slot:     e.slots[spec.Slot],
		admitted: make(chan struct{}),
		gone:     make(chan struct{}),
		finished: make(chan struct{}),
		j:        j,
		class:    classOf(j.Trigger),
	}
	en.rec = Record{
		QueuedAt: time.Now(),
		ID:       j.ID,
		Kind:     j.Kind,
		Scope:    j.Scope,
		Trigger:  j.Trigger,
		Owner:    j.Owner,
		State:    StateQueued,
		Phase:    PhaseQueued,
		Rev:      1,
	}
	en.rec.Step.Of = len(spec.Phases)
	if spec.MaxItems > 0 {
		n := spec.Items(j.Payload)
		if n < 1 || n > spec.MaxItems {
			return nil, ErrBatchSize
		}
		en.rec.Lines = make([]Line, n)
		for i := range en.rec.Lines {
			en.rec.Lines[i].State = LineQueued
		}
	}
	if spec.Kept > 0 {
		b, err := json.Marshal(j.Payload)
		if err != nil {
			return nil, &Error{Op: "marshal payload", cause: holdCause(err)}
		}
		en.rec.Payload = b
	}
	return en, nil
}

// joinLocked answers the waiting job j joins: one of its kind and scope
// (rule 1), else one whose kind covers it (rule 2); joined is false for a
// match whose record is still being written, to wait on.
func (e *Executor[P]) joinLocked(j *Job[P]) (q *job[P], joined bool) {
	for _, q := range e.live {
		if q.waiting() && q.sameScope(j) {
			return q, q.state != stateAdmitting
		}
	}
	for _, q := range e.live {
		if q.waiting() && q.spec.Covers != nil && q.spec.Covers(q.j, *j) {
			return q, q.state != stateAdmitting
		}
	}
	return nil, false
}

// sameScope reports whether the job is of j's kind and scope, and of j's
// owner for a proposing kind, whose proposal is its owner's.
func (en *job[P]) sameScope(j *Job[P]) bool {
	return en.j.Kind == j.Kind && en.j.Scope == j.Scope && (!en.spec.Proposes || en.j.Owner == j.Owner)
}

// waiting reports whether the job is admitting or queued.
func (en *job[P]) waiting() bool { return en.state == stateAdmitting || en.state == stateQueued }

// answerLocked answers the newest job that serves j, which j joins (rule 3).
// Otherwise a Fresh kind refuses j with *RecentError inside the window after
// its scope's last moving end (rule 4). A nil job and error leave j to be
// queued.
func (e *Executor[P]) answerLocked(j *Job[P]) (*job[P], error) {
	var run *job[P]
	for _, q := range e.live {
		if q.serves(j) && (run == nil || q.startedAt.After(run.startedAt)) {
			run = q
		}
	}
	if run != nil {
		return run, nil
	}
	if until, held := e.recent[ScheduledScope{Kind: j.Kind, Scope: j.Scope}]; held && time.Now().Before(until) {
		return nil, &RecentError{Until: until.UTC()}
	}
	return nil, nil
}

// fullLocked reports whether a new waiting job of j's owner is past a bound.
func (e *Executor[P]) fullLocked(j *Job[P]) bool {
	return e.waiting >= e.maxQueued || (j.Owner != "" && e.owners[j.Owner] >= e.maxPerOwner)
}

// insert writes en's queued record with its key, keeps the record the store
// answers, whose QueuedAt is the store's stamp, and answers a copy of it; a
// kind that keeps no record answers its own. A key a stored record already
// holds writes nothing and answers that record, replayed. An exact
// ErrCapacity reaches the caller as it is, since it names the store's bound
// and not a fault; a decorated one keeps that class rather than the store's
// text.
func (e *Executor[P]) insert(ctx context.Context, en *job[P]) (_ Record, replayed bool, _ error) {
	if en.spec.Kept == 0 {
		return en.rec.clone(), false, nil
	}
	stored, replayed, err := e.records.Insert(ctx, en.rec, en.j.Key)
	if err != nil {
		if err == ErrCapacity {
			return Record{}, false, err
		}
		if errors.Is(err, ErrCapacity) {
			return Record{}, false, &Error{Class: ErrCapacity, Op: "insert record", cause: holdCause(err)}
		}
		return Record{}, false, storeFault("insert record", err)
	}
	if replayed {
		return stored, true, nil
	}
	en.recMu.Lock()
	en.rec = stored
	en.recMu.Unlock()
	return stored.clone(), false, nil
}

// refuse writes the record of a request the queue has no place for and ends
// it skipped, queue_full; a replayed key answers its stored job instead.
func (e *Executor[P]) refuse(ctx context.Context, en *job[P]) (Started, error) {
	rec, replayed, err := e.insert(ctx, en)
	switch {
	case err != nil:
		return Started{}, err
	case replayed:
		return replayOf(&rec, en.j.Key)
	}
	e.post(en, &Transition{Phase: PhaseQueued, At: en.rec.QueuedAt})
	e.ended(ctx, en, queueFull)
	return Started{}, ErrQueueFull
}

// ended writes the end of a job that never ran, takes it out of the live
// jobs and tells the Observer. A panic out of the end's write leaves the
// record open, as a failed write does, and still takes the job out.
func (e *Executor[P]) ended(ctx context.Context, en *job[P], end End) {
	gone := false
	defer func() {
		if !gone {
			e.unlive(en, time.Now())
		}
	}()
	stored, at, _ := e.end(ctx, en, end)
	// Posted before unlive re-arms a stand-in's scope, as finish does.
	e.post(en, &Transition{Phase: en.rec.Phase, Result: stored.Result, At: at})
	e.unlive(en, at)
	gone = true
}

// unlive takes a job that never ran, ended at at, out of the live jobs and
// re-arms a scheduled scope whose stand-in wake waited on it.
func (e *Executor[P]) unlive(en *job[P], at time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.removeLocked(en)
	e.releaseStandInLocked(en.j.ID, at)
}

// endedAll writes the end each job left the queue with, as ended does. Each
// later end is written by defer, so a panic out of app code in one still
// ends the rest before it propagates.
func (e *Executor[P]) endedAll(ctx context.Context, ens []*job[P]) {
	if len(ens) == 0 {
		return
	}
	defer e.endedAll(ctx, ens[1:])
	e.ended(ctx, ens[0], *ens[0].stopEnd)
}

// endDequeued is endedAll for the jobs a hold or shutdown dequeued under the
// write writeLocked counted, which it ends by defer.
func (e *Executor[P]) endDequeued(ctx context.Context, ens []*job[P]) {
	defer e.wrote()
	e.endedAll(ctx, ens)
}
