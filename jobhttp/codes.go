package jobhttp

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

const (
	codeQueueFull       httpserver.ErrorCode = "queue_full"
	codeCapacity        httpserver.ErrorCode = "job_capacity"
	codeRecent          httpserver.ErrorCode = "job_recent"
	codeRunning         httpserver.ErrorCode = "job_running"
	codeUnknownJob      httpserver.ErrorCode = "job_unknown"
	codeNotCancellable  httpserver.ErrorCode = "job_not_cancellable"
	codeNotOwned        httpserver.ErrorCode = "job_not_owned"
	codeCommitting      httpserver.ErrorCode = "job_committing"
	codeUnknownLine     httpserver.ErrorCode = "line_unknown"
	codeUnknownProposal httpserver.ErrorCode = "proposal_unknown"
	codeNotYielded      httpserver.ErrorCode = "job_not_yielded"
)

// CodeSpecs answers the codes the job rows and the start rows answer, for
// Catalog.AddOwned. store_unavailable is the recovery gate's and is not
// declared here.
func CodeSpecs() map[httpserver.ErrorCode]httpserver.CodeSpec {
	return map[httpserver.ErrorCode]httpserver.CodeSpec{
		codeQueueFull:       {Status: http.StatusServiceUnavailable, Remediation: "Wait for the Retry-After delay, then start the job again.", NoEffect: true},
		codeCapacity:        {Status: http.StatusServiceUnavailable, Remediation: "Wait for older jobs to age out of the record store, then start the job again.", NoEffect: true},
		codeRecent:          {Status: http.StatusTooManyRequests, Remediation: "The job ran recently; wait for the Retry-After delay to run it again.", NoEffect: true},
		codeRunning:         {Status: http.StatusConflict, Remediation: "List the jobs of this kind for the job already queued or running in this scope; start again once it has ended.", NoEffect: true},
		codeUnknownJob:      {Status: http.StatusNotFound, Remediation: "List the jobs again; no job has this id.", NoEffect: true},
		codeNotCancellable:  {Status: http.StatusConflict, Remediation: "Read the job again; it has ended.", NoEffect: true},
		codeNotOwned:        {Status: http.StatusForbidden, Remediation: "Ask an admin, or the job's starter where its kind allows, to act on it.", NoEffect: true},
		codeCommitting:      {Status: http.StatusConflict, Remediation: "The job is writing its result and will end shortly; read it after the Retry-After delay.", NoEffect: true},
		codeUnknownLine:     {Status: http.StatusNotFound, Remediation: "Read the job again; it has no line of this number.", NoEffect: true},
		codeUnknownProposal: {Status: http.StatusNotFound, Remediation: "Run the job that proposes it again; the proposal expired or was never held.", NoEffect: true},
		codeNotYielded:      {Status: http.StatusConflict, Remediation: "Read the job again; it is queued, running or ended, not waiting to return.", NoEffect: true},
	}
}

// The Retry-After of the codes that carry a fixed one.
const (
	queueRetry     = 5 * time.Second
	capacityRetry  = 60 * time.Second
	committedRetry = 5 * time.Second
)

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
		return &httpwire.Error{Code: codeQueueFull, Message: "the job queue is full", RetryAfter: queueRetry}
	case errors.Is(err, scheduler.ErrCapacity):
		return &httpwire.Error{Code: codeCapacity, Message: "the record store has no room for another job", RetryAfter: capacityRetry}
	case errors.Is(err, scheduler.ErrUnknownJob):
		return &httpwire.Error{Code: codeUnknownJob, Message: "no job has this id"}
	case errors.Is(err, scheduler.ErrNotCancellable):
		return &httpwire.Error{Code: codeNotCancellable, Message: "the job has ended"}
	case errors.Is(err, scheduler.ErrCommitting):
		return &httpwire.Error{Code: codeCommitting, Message: "the job is committing its result", RetryAfter: committedRetry}
	case errors.Is(err, scheduler.ErrUnknownLine):
		return &httpwire.Error{Code: codeUnknownLine, Message: "the job has no line of this number"}
	case errors.Is(err, scheduler.ErrCursorInvalid):
		return &httpwire.Error{Code: "cursor_invalid", Message: "the cursor does not open for this list"}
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
// grammar or too many items is the body's, so it answers bad_body, with
// fixed text since the scope holds the body's operands.
func startRefusal(err error) error {
	if errors.Is(err, scheduler.ErrScope) || errors.Is(err, scheduler.ErrBatchSize) {
		return &httpwire.Error{Code: "bad_body", Message: "the body asks for a job its kind refuses"}
	}
	return refusal(err)
}

func unavailable() *httpwire.Error {
	return &httpwire.Error{Code: "store_unavailable", Message: "the job record store is unavailable"}
}
