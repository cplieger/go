package jobhttp

import (
	"context"
	"errors"
	"net/http"
	"reflect"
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
// the Adapter's Specs. store_unavailable, which the rows
// also answer, is httpwire's. Each wait is a default an answer's own wait
// replaces: job_committing's answers carry their own, and job_recent's the
// time left in the join's window. queue_full is not NoEffect, since a start
// refused at the queue or proposal bound, of a kind that keeps records, has
// its record inserted and ended skipped, so its answers carry their wait
// (owner's ErrQueueFull entry), which only a NoEffect 503 may default.
func CodeSpecs() map[errcode.Code]httpwire.Spec {
	return map[errcode.Code]httpwire.Spec{
		codeQueueFull:       {Status: http.StatusServiceUnavailable, Remediation: "Wait for the Retry-After delay, then start the job again."},
		codeCapacity:        {Status: http.StatusServiceUnavailable, Remediation: "Wait for older jobs to age out of the record store, then start the job again.", NoEffect: true, RetryAfter: time.Minute},
		codeRecent:          {Status: http.StatusTooManyRequests, Remediation: "The job ran recently; wait for the Retry-After delay to run it again.", NoEffect: true, RetryAfter: time.Second},
		codeRunning:         {Status: http.StatusConflict, Remediation: "List the jobs you may read for the job that holds this start, of this kind and scope, or a queued job of a kind that covers it, whose scope may differ; start again once it has ended.", NoEffect: true},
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

// The wait queue_full's and job_committing's answers carry.
const answerRetry = 5 * time.Second

// owner maps scheduler's sentinels and error types to the codes the rows
// answer, each with jobhttp's text in place of the sentinel's. Adapter
// hands it to each table listing the adapter, which tries it on every row,
// the app's start rows included, for a code that row lists.
func owner() *httpwire.Owner {
	return &httpwire.Owner{
		Name: "scheduler",
		Sentinels: map[string]error{
			"ErrUnknownKind": scheduler.ErrUnknownKind, "ErrScope": scheduler.ErrScope,
			"ErrTooManyScopes": scheduler.ErrTooManyScopes, "ErrLease": scheduler.ErrLease,
			"ErrCovered": scheduler.ErrCovered, "ErrYieldTooLong": scheduler.ErrYieldTooLong,
			"ErrBatchSize": scheduler.ErrBatchSize, "ErrProposed": scheduler.ErrProposed,
			"ErrQueueFull": scheduler.ErrQueueFull, "ErrCapacity": scheduler.ErrCapacity,
			"ErrRecent": scheduler.ErrRecent, "ErrUnknownJob": scheduler.ErrUnknownJob,
			"ErrNotCancellable": scheduler.ErrNotCancellable, "ErrCommitting": scheduler.ErrCommitting,
			"ErrUnknownLine": scheduler.ErrUnknownLine, "ErrStoreUnavailable": scheduler.ErrStoreUnavailable,
			"ErrKeyMismatch": scheduler.ErrKeyMismatch, "ErrCursorInvalid": scheduler.ErrCursorInvalid,
			"ErrGroupSurvived": scheduler.ErrGroupSurvived,
		},
		Types: map[string]reflect.Type{
			"CoveredError": reflect.TypeFor[*scheduler.CoveredError](),
			"RecentError":  reflect.TypeFor[*scheduler.RecentError](),
			"Error":        reflect.TypeFor[*scheduler.Error](),
		},
		Outside: map[string]string{
			"ErrUnknownKind":   "BindStart refuses a kind its executor does not run, so no start meets it",
			"ErrTooManyScopes": "Executor.Schedule's, which no row calls",
			"ErrLease":         "Executor.Schedule's, which no row calls",
			"ErrCovered":       "Run.Yield's, inside a job's Run",
			"ErrYieldTooLong":  "Run.Yield's, inside a job's Run",
			"ErrProposed":      "Run.Propose's, inside a job's Run",
			"ErrRecent":        "answered through *RecentError, whose Until gives the Retry-After",
			"ErrKeyMismatch":   "the start rows are unkeyed, so no start reuses a key",
			"ErrGroupSurvived": "Command.Wait's, inside a job's Run",
		},
		Through: map[string]string{
			"CoveredError": "Run.Yield's, matched as ErrCovered",
			"Error":        "a failed operation, answered through its Class's entry",
		},
		// A scope outside the grammar or too many items is the body's: its
		// text is fixed, since the scope holds the body's operands.
		Codes: []httpwire.OwnerCode{
			{Err: scheduler.ErrScope, Code: codeInvalid, Answer: said(codeInvalid, "the body asks for a job its kind refuses", 0)},
			{Err: scheduler.ErrBatchSize, Code: codeInvalid, Answer: said(codeInvalid, "the body asks for a job its kind refuses", 0)},
			{Err: scheduler.ErrQueueFull, Code: codeQueueFull, Answer: said(codeQueueFull, "the job queue is full", answerRetry)},
			{Err: scheduler.ErrCapacity, Code: codeCapacity, Answer: said(codeCapacity, "the record store has no room for another job", 0)},
			{Err: scheduler.ErrUnknownJob, Code: codeUnknownJob, Answer: said(codeUnknownJob, "no job has this id", 0)},
			{Err: scheduler.ErrNotCancellable, Code: codeNotCancellable, Answer: said(codeNotCancellable, "the job has ended", 0)},
			{Err: scheduler.ErrCommitting, Code: codeCommitting, Answer: said(codeCommitting, "the job is committing its result", answerRetry)},
			{Err: scheduler.ErrUnknownLine, Code: codeUnknownLine, Answer: said(codeUnknownLine, "the job has no line of this number", 0)},
			{Err: scheduler.ErrCursorInvalid, Code: codeCursorStale, Answer: said(codeCursorStale, "the cursor's position is no longer in the history", 0)},
			{Err: scheduler.ErrStoreUnavailable, Code: codeStoreDown, Answer: said(codeStoreDown, "the job record store is unavailable", 0)},
			{Type: reflect.TypeFor[*scheduler.RecentError](), Code: codeRecent, Answer: recentAnswer},
		},
	}
}

// said answers an OwnerCode's Answer of code with message and retry, the
// wait the answer carries; 0 leaves the code's catalog default, if any.
func said(code errcode.Code, message string, retry time.Duration) func(error, time.Time) *httpwire.Error {
	return func(error, time.Time) *httpwire.Error {
		return &httpwire.Error{Code: code, Message: message, RetryAfter: retry}
	}
}

// recentAnswer answers a *scheduler.RecentError with the time left until
// its Until as the wait, under a second included; once Until has passed,
// with none, so the answer carries job_recent's default.
func recentAnswer(err error, now time.Time) *httpwire.Error {
	recent, _ := errors.AsType[*scheduler.RecentError](err) // the entry's Type
	return &httpwire.Error{Code: codeRecent, Message: "the job ran recently", RetryAfter: max(recent.Until.Sub(now), 0)}
}

// errUnnamed answers a jobs.list position the row sealed that does not
// parse: a fault no code names.
var errUnnamed = errors.New("jobhttp: an error no code of the row names")

// storeRefusal answers a failed Records call as ErrStoreUnavailable, which
// owner answers store_unavailable once no sentinel the error carries
// answers a code of the row: every other error of the store is a fault of
// it. An exact context error stays as it is, the request's own ending; a
// decorated one renders only its class, and still matches what it wraps
// under errors.Is. The answer never renders the store's text, which can
// name its file.
func storeRefusal(err error) error {
	switch {
	case err == context.Canceled, err == context.DeadlineExceeded: // the bare sentinel only; a decorated one is boxed below
		return err
	case errors.Is(err, context.Canceled):
		return storeError{class: context.Canceled, err: err}
	case errors.Is(err, context.DeadlineExceeded):
		return storeError{class: context.DeadlineExceeded, err: err}
	}
	return storeError{class: scheduler.ErrStoreUnavailable, err: err}
}

// storeError carries a store's error to owner's entries by errors.Is under
// its class, and renders only the class. It has no Unwrap or As, so
// errors.As never hands the store's error, whose text can name its file,
// back out.
type storeError struct{ class, err error }

func (e storeError) Error() string { return e.class.Error() }

func (e storeError) Is(target error) bool { return target == e.class || errors.Is(e.err, target) }

// schedulerRefusal answers an Executor call's err for a row. The scheduler
// makes no *httpwire.Error, so one its chain holds is another party's (the
// store's, or a kept payload's MarshalJSON's) and is never the answer: the
// error is answered as storeRefusal answers a failed Records call. Any
// other error is answered as owner maps it.
func schedulerRefusal(err error) error {
	if _, ok := errors.AsType[*httpwire.Error](err); ok {
		return storeRefusal(err)
	}
	return err
}

// running is a start's refusal when the scheduler joined it to another job
// with no JoinUntil: one queued or running in its scope, ended since the join
// included, or a proposing kind's job holding its owner's proposal of the
// scope.
func running() *httpwire.Error {
	return &httpwire.Error{Code: codeRunning, Message: "a job of this scope is already queued or running"}
}

// startFuncError carries a StartFunc's error to owner's entries by
// errors.Is, and by errors.As to the *scheduler.RecentError a start row
// answers only: the app's text can hold the body's operands, so no other
// error it wraps, an *httpwire.Error included, is handed back out.
type startFuncError struct{ err error }

func (startFuncError) Error() string { return "jobhttp: the StartFunc failed" }

func (e startFuncError) Is(target error) bool { return errors.Is(e.err, target) }

func (e startFuncError) As(target any) bool {
	t, ok := target.(**scheduler.RecentError)
	return ok && errors.As(e.err, t)
}
