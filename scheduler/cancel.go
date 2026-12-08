package scheduler

import "context"

// Cancel ends a queued job cancelled without running, its record being written
// included, and cancels a running or yielded job's context so it ends cancelled
// at the phase it reached, committing nothing. stopping is true only while the
// job still has to return. It answers ErrCommitting once Commit answered true,
// ErrNotCancellable for a job that ended otherwise, ErrUnknownJob for an
// unknown id or an ended job whose kind keeps no record; a repeat answers nil
// while the job is live or its record kept. A failed read of an ended job's
// record answers ErrStoreUnavailable, or the context's error.
func (e *Executor[P]) Cancel(ctx context.Context, id ID) (stopping bool, err error) {
	e.mu.Lock()
	en := e.findLocked(id)
	switch {
	case en == nil:
		e.mu.Unlock()
		return false, e.cancelledBefore(ctx, id)
	case en.state == stateAdmitting:
		defer e.mu.Unlock()
		switch {
		case en.stopEnd == nil:
			// admit ends it once its record is written.
			en.stopEnd = &End{Result: ResultCancelled}
		case en.stopEnd.Result != ResultCancelled:
			return false, ErrNotCancellable
		}
		return false, nil
	case en.state == stateEnded:
		// Left the queue; its end is being written.
		e.mu.Unlock()
		if en.stopEnd.Result == ResultCancelled {
			return false, nil
		}
		return false, ErrNotCancellable
	case en.state == stateQueued:
		end := End{Result: ResultCancelled}
		e.dequeueLocked(en, end)
		e.writeLocked()
		e.mu.Unlock()
		defer e.wrote()
		e.ended(ctx, en, end)
		return false, nil
	}
	defer e.mu.Unlock()
	switch {
	case en.stopped:
		return !en.returned, nil
	case en.returned:
		return false, ErrNotCancellable
	case en.committing:
		return false, ErrCommitting
	}
	e.stopLocked(en, End{Result: ResultCancelled})
	return true, nil
}

// cancelledBefore answers a Cancel of a job that is no longer live from its
// record: nil for a repeat of a cancel that ended it, else ErrNotCancellable.
func (e *Executor[P]) cancelledBefore(ctx context.Context, id ID) error {
	if e.records == nil {
		return ErrUnknownJob
	}
	rec, ok, err := e.records.Get(ctx, id)
	switch {
	case err != nil:
		return storeFault("read record", err)
	case !ok:
		return ErrUnknownJob
	case rec.End != nil && rec.End.Result == ResultCancelled:
		return nil
	}
	return ErrNotCancellable
}

// CredentialEnded stops each job of an OnBehalf kind that credential
// started: it ends cancelled with reason credential_ended, and one not yet
// running, its record being written included, never runs. A job in its
// commit step completes.
func (e *Executor[P]) CredentialEnded(credential string) {
	if credential == "" {
		return
	}
	end := End{Result: ResultCancelled, Reasons: []Reason{{Code: ReasonCredentialEnded}}}
	var dequeued []*job[P]
	e.mu.Lock()
	for _, en := range e.live {
		if !en.spec.OnBehalf || en.j.Owner != credential {
			continue
		}
		switch {
		case en.state == stateAdmitting:
			// admit ends it once its record is written.
			stop := end
			en.stopEnd = &stop
		case en.state == stateQueued:
			dequeued = append(dequeued, en)
		case en.state == stateRunning && !en.stopped && !en.returned && !en.committing:
			e.stopLocked(en, end)
		}
	}
	for _, en := range dequeued {
		e.dequeueLocked(en, end)
	}
	e.writeLocked()
	e.mu.Unlock()
	defer e.wrote()
	e.endedAll(context.Background(), dequeued)
}
