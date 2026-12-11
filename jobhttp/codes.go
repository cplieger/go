package jobhttp

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

const (
	codeQueueFull       errcode.Code = "queue_full"
	codeCapacity        errcode.Code = "job_capacity"
	codeRecent          errcode.Code = "job_recent"
	codeRunning         errcode.Code = "job_running"
	codeUnknownJob      errcode.Code = "job_unknown"
	codeNotCancellable  errcode.Code = "job_not_cancellable"
	codeNotOwned        errcode.Code = "job_not_owned"
	codeCommitting      errcode.Code = "job_committing"
	codeUnknownLine     errcode.Code = "line_unknown"
	codeUnknownProposal errcode.Code = "proposal_unknown"
	codeNotYielded      errcode.Code = "job_not_yielded"
	codeInvalid         errcode.Code = "job_invalid"
	codeCursorStale     errcode.Code = "job_cursor_stale"
	codeStoreDown       errcode.Code = "store_unavailable"
	// codeForbidden is the app's guard's code, so the app's catalog holds it.
	codeForbidden errcode.Code = "auth_forbidden"
)

// CodeSpecs answers the codes the job rows and the start rows answer, as
// its own set for httpwire.NewCatalog. store_unavailable, which the rows
// also answer, is httpwire's. job_capacity and queue_full have fixed catalog
// delays; job_recent and job_committing carry a Retry-After on each answer.
func CodeSpecs() map[errcode.Code]httpwire.Spec {
	return map[errcode.Code]httpwire.Spec{
		codeQueueFull:       {Status: http.StatusServiceUnavailable, Remediation: "Wait for the Retry-After delay, then start the job again.", NoEffect: true, RetryAfter: 5 * time.Second},
		codeCapacity:        {Status: http.StatusServiceUnavailable, Remediation: "Wait for older jobs to age out of the record store, then start the job again.", NoEffect: true, RetryAfter: time.Minute},
		codeRecent:          {Status: http.StatusTooManyRequests, Remediation: "The job ran recently; wait for the Retry-After delay to run it again.", NoEffect: true},
		codeRunning:         {Status: http.StatusConflict, Remediation: "List the jobs of this kind for the job already queued or running in this scope; start again once it has ended.", NoEffect: true},
		codeUnknownJob:      {Status: http.StatusNotFound, Remediation: "List the jobs again; no job has this id.", NoEffect: true},
		codeNotCancellable:  {Status: http.StatusConflict, Remediation: "Read the job again; it has ended.", NoEffect: true},
		codeNotOwned:        {Status: http.StatusForbidden, Remediation: "Ask an admin, or the job's starter where its kind allows, to act on it.", NoEffect: true},
		codeCommitting:      {Status: http.StatusConflict, Remediation: "The job is writing its result and will end shortly; read it after the Retry-After delay.", NoEffect: true},
		codeUnknownLine:     {Status: http.StatusNotFound, Remediation: "Read the job again; it has no line of this number.", NoEffect: true},
		codeUnknownProposal: {Status: http.StatusNotFound, Remediation: "Run the job that proposes it again; the proposal expired or was never held.", NoEffect: true},
		codeNotYielded:      {Status: http.StatusConflict, Remediation: "Read the job again; it is queued, running or ended, not waiting to return.", NoEffect: true},
		codeInvalid:         {Status: http.StatusBadRequest, Remediation: "Change the request so it asks for a job its kind accepts, then send it again.", NoEffect: true},
		codeCursorStale:     {Status: http.StatusBadRequest, Remediation: "Read the history again from its first page, without a cursor.", NoEffect: true},
	}
}

// The Retry-After job_committing answers carry.
const committedRetry = 5 * time.Second

// refusal answers the code a scheduler error is answered with, else
// errUnnamed.
func refusal(err error) error { return refusalOr(err, errUnnamed) }

// refusalOr answers the code a scheduler error is answered with, else
// fallback. A context error answers its bare sentinel: it is the request's
// own ending.
func refusalOr(err, fallback error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, scheduler.ErrQueueFull):
		return &httpwire.Error{Code: codeQueueFull, Message: "the job queue is full"}
	case errors.Is(err, scheduler.ErrCapacity):
		return &httpwire.Error{Code: codeCapacity, Message: "the record store has no room for another job"}
	case errors.Is(err, scheduler.ErrUnknownJob):
		return &httpwire.Error{Code: codeUnknownJob, Message: "no job has this id"}
	case errors.Is(err, scheduler.ErrNotCancellable):
		return &httpwire.Error{Code: codeNotCancellable, Message: "the job has ended"}
	case errors.Is(err, scheduler.ErrCommitting):
		return &httpwire.Error{Code: codeCommitting, Message: "the job is committing its result", RetryAfter: committedRetry}
	case errors.Is(err, scheduler.ErrUnknownLine):
		return &httpwire.Error{Code: codeUnknownLine, Message: "the job has no line of this number"}
	case errors.Is(err, scheduler.ErrCursorInvalid):
		return &httpwire.Error{Code: codeCursorStale, Message: "the cursor's position is no longer in the history"}
	case errors.Is(err, scheduler.ErrStoreUnavailable):
		return unavailable()
	}
	if recent, ok := errors.AsType[*scheduler.RecentError](err); ok {
		return &httpwire.Error{Code: codeRecent, Message: "the job ran recently", RetryAfter: max(time.Until(recent.Until), time.Second)}
	}
	return fallback
}

// errUnnamed stands for an error no code names. httpwire logs the error a
// row returns, and a store's or an app's error text can hold a key, a
// credential, a body operand or a cursor, so none of it is passed on.
var errUnnamed = errors.New("jobhttp: an error no code of the row names")

// storeRefusal answers a failed Records call: its sentinel's code, else
// store_unavailable, since every other error of the store is a fault of it.
func storeRefusal(err error) error { return refusalOr(err, unavailable()) }

// running is a start's refusal when the scheduler answered it with another
// job: one queued or running in its scope, or a proposing kind's job
// holding its owner's proposal of the scope.
func running() *httpwire.Error {
	return &httpwire.Error{Code: codeRunning, Message: "a job of this scope is already queued or running"}
}

// startRefusal answers a failed Executor.Start. A scope outside the
// grammar or too many items is the body's, so it answers job_invalid, with
// fixed text since the scope holds the body's operands.
func startRefusal(err error) error {
	if errors.Is(err, scheduler.ErrScope) || errors.Is(err, scheduler.ErrBatchSize) {
		return &httpwire.Error{Code: codeInvalid, Message: "the body asks for a job its kind refuses"}
	}
	return refusal(err)
}

func unavailable() *httpwire.Error {
	return &httpwire.Error{Code: codeStoreDown, Message: "the job record store is unavailable"}
}
