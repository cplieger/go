// Package jobs brings an app's background jobs into its API: the calls to
// list, watch and end them, and one start call per kind.
package jobs

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/process/job"
)

// The permissions the calls of Calls need. Each start call names its own.
var (
	Read = api.Permission{Name: "jobs.read", About: "See the background jobs."}
	Stop = api.Permission{Name: "jobs.cancel", About: "Cancel a background job for everybody."}
)

// The refusals of the calls.
var (
	NoJob    = api.Code{Name: "no_such_job", Status: http.StatusNotFound, About: "No job has this id, or it is no longer kept."}
	Ended    = api.Code{Name: "job_ended", Status: http.StatusConflict, About: "The job has ended already."}
	TooLate  = api.Code{Name: "job_saving", Status: http.StatusConflict, About: "The job is saving its result and cannot be stopped anymore."}
	Running  = api.Code{Name: "job_running", Status: http.StatusConflict, About: "The same work is waiting or running."}
	TooMany  = api.Code{Name: "too_many_jobs", Status: http.StatusTooManyRequests, About: "Too many jobs are waiting. Try again once some have ended."}
	NotYours = api.Code{Name: "not_your_job", Status: http.StatusConflict, About: "You did not ask for this job. To end it for everybody use jobs.cancel."}
)

// JobList is the answer of jobs.list.
type JobList struct {
	// The waiting and running jobs in the order asked, then the ended ones, the newest first.
	Items []job.Job `json:"items"`
	// The next starts by time.
	Schedule []job.PlannedJob `json:"schedule"`
}

// StartedJob is the answer of a start.
type StartedJob struct {
	Job job.Job `json:"job"`
	// What the start did: it began, it joined the same work, or it waits for its turn.
	How job.HowStarted `json:"how"`
}

// hold is how long jobs.wait waits, less than a proxy in front lets a line be
// silent.
var hold = 50 * time.Second

type one struct {
	ID string `path:"id"`
}

// Kind is the kind of thing api.Changes tells when a job changes.
const Kind = "jobs"

// New makes the app's runner, and the calls every app with jobs has. With
// changes, an open page hears of each change of a job; cfg.Changed is called
// too if it is set. Put Read and Stop into the app's permissions.
func New(ctx context.Context, cfg job.Config, changes *api.Changes) (*job.Runner, []api.Call, error) {
	var shows []string
	if changes != nil {
		shows = []string{Kind}
		tell, also := changes.Kind(Kind, Read.Name).Within(time.Second), cfg.Changed // progress comes each second
		cfg.Changed = func(id, kind string) {
			tell.Changed(id)
			if also != nil {
				also(id, kind)
			}
		}
	}
	r, err := job.New(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	return r, calls(r, shows), nil
}

func calls(r *job.Runner, shows []string) []api.Call {
	return []api.Call{
		{
			Name: "jobs.list", Method: http.MethodGet, Path: "/api/jobs", Needs: Read.Name, Shows: shows,
			About: "Lists the background jobs and when the timed ones start again.",
			Handle: api.Do(func(context.Context, struct{}) (JobList, error) {
				all := JobList{Items: r.List(), Schedule: r.Schedule()}
				if all.Schedule == nil {
					all.Schedule = []job.PlannedJob{}
				}
				return all, nil
			}),
		},
		{
			Name: "jobs.get", Method: http.MethodGet, Path: "/api/jobs/{id}", Needs: Read.Name, Shows: shows, Codes: []api.Code{NoJob},
			About: "Shows one background job.",
			Handle: api.Do(func(_ context.Context, in one) (job.Job, error) {
				rec, ok := r.Get(in.ID)
				if !ok {
					return rec, refusal(job.ErrUnknownJob)
				}
				return rec, nil
			}),
		},
		{
			Name: "jobs.wait", Method: http.MethodGet, Path: "/api/jobs/{id}/wait", Needs: Read.Name, Hold: hold, Codes: []api.Code{NoJob},
			About: "Waits until a background job has ended and shows it. After fifty seconds it shows the job as it is: ask again.",
			Handle: api.Do(func(ctx context.Context, in one) (job.Job, error) {
				rec, err := r.Wait(ctx, in.ID)
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return after(r, in.ID, nil)
				}
				if err != nil {
					return rec, refusal(err)
				}
				return rec, nil
			}),
		},
		{
			Name: "jobs.leave", Method: http.MethodPost, Path: "/api/jobs/{id}/leave", Needs: Read.Name, Codes: []api.Code{NoJob, Ended, TooLate, NotYours},
			About: "Takes back what you asked for. The job goes on while somebody else waits for it.",
			Handle: api.Do(func(ctx context.Context, in one) (job.Job, error) {
				who := caller(ctx)
				if rec, ok := r.Get(in.ID); ok && !rec.State.Ended() && !slices.Contains(rec.By, who) {
					return rec, refusal(errNotYours)
				}
				return after(r, in.ID, r.Leave(in.ID, who))
			}),
		},
		{
			Name: "jobs.cancel", Method: http.MethodPost, Path: "/api/jobs/{id}/cancel", Needs: Stop.Name, Codes: []api.Code{NoJob, Ended, TooLate},
			About:  "Cancels a background job for everybody who asked for it.",
			Handle: api.Do(func(_ context.Context, in one) (job.Job, error) { return after(r, in.ID, r.Cancel(in.ID)) }),
		},
	}
}

// Start gives the call that starts kind at path; the kind "scan" is started
// by "scan.start". needs is its permission,
// never api.Public: a job belongs to somebody. what turns the request into the
// job's target and input, or refuses with one of codes.
func Start[In any](r *job.Runner, kind, path, needs, about string, what func(context.Context, In) (target string, input any, err error), codes ...api.Code) api.Call {
	if needs == api.Public {
		needs = "" // api.New refuses a call that names none
	}
	return api.Call{
		Name: kind + ".start", Method: http.MethodPost, Path: path, Needs: needs, About: about, Status: http.StatusAccepted,
		Codes: append([]api.Code{Running, TooMany, api.Stopping}, codes...),
		Handle: api.Do(func(ctx context.Context, in In) (StartedJob, error) {
			target, input, err := what(ctx, in)
			if err != nil {
				return StartedJob{}, err
			}
			rec, how, err := r.Start(ctx, kind, target, caller(ctx), input)
			if err != nil {
				return StartedJob{}, refusal(err)
			}
			return StartedJob{Job: rec, How: how}, nil
		}),
	}
}

func caller(ctx context.Context) string {
	if who := api.Caller(ctx); who != nil {
		return who.ID
	}
	return ""
}

func after(r *job.Runner, id string, err error) (job.Job, error) {
	if err != nil {
		return job.Job{}, refusal(err)
	}
	rec, ok := r.Get(id)
	if !ok {
		return rec, refusal(job.ErrUnknownJob)
	}
	return rec, nil
}

var errNotYours = errors.New("jobs: asked for by somebody else")

// refusal is what a caller hears of err; anything unknown stays an internal
// error, with its text in the log only.
func refusal(err error) error {
	for _, known := range []struct {
		err  error
		code api.Code
	}{
		{job.ErrUnknownJob, NoJob},
		{job.ErrEnded, Ended},
		{job.ErrTooLate, TooLate},
		{job.ErrRunning, Running},
		{job.ErrFull, TooMany},
		{job.ErrStopped, api.Stopping},
		{errNotYours, NotYours},
	} {
		if errors.Is(err, known.err) {
			return api.Refuse(known.code, known.code.About)
		}
	}
	return err
}
