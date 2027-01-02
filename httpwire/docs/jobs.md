# Jobs over the API

A job is work that goes on after its request was answered, such as a scan. Your app runs its jobs and keeps their records itself. This page says what their calls look like, so that one client and one set of screens fit every app.

- A **kind** names what a job does, such as `scan`.
- A **scope** is what it covers, such as one source, or everything.
- Its **owner** is the credential that started it: `PrincipalOf(ctx).Credential()`. A job that a timer started has none.

Give the job `httpwire.Detached(ctx)`, where `ctx` is that of the call that starts it. It does not end with the request, and still knows who began it.

## The calls

| Call | Address | What it answers |
| --- | --- | --- |
| `jobs.list` | `GET /jobs` | The queued, running and recently ended jobs, a page at a time |
| `jobs.get` | `GET /jobs/{id}` | One job: its state, its progress, and how it ended |
| `ended_jobs.list` | `GET /ended-jobs` | The ended jobs, newest first, a page at a time. Leave it out if you keep none, or if your activity log shows them |
| `jobs.cancel` | `POST /jobs/{id}/cancel` | The job after somebody asked it to stop |
| one start for each kind | your own, such as `POST /library/scan` | 202 and the job's receipt |

`jobs.list` and `ended_jobs.list` take `kind`, once or more often. Without it they answer every kind that the caller may read.

## Starting one

- **A start answers 202 with a receipt:** the job's id, kind, scope and state, and nothing that changes later. The client then reads `jobs.get`.
- **A second start while the first one runs** has one of two outcomes. Say in the row's description which one your start has.
  - **It is queued,** where the waiting starts share one run. Each start gets a job of its own, the next run carries all of them, and everybody sees their own job end.
  - **It is refused,** where each run costs something. `job_running` answers while a job is queued or running that covers this kind and scope, with no job in the answer. A full check covers a quick one, for example, so name the kinds that cover it. The client finds the job in `jobs.list`.
- **Too soon after the last one** answers `job_recent`, with the time from which on it is worth it. It keeps a second press, or a second person, from repeating work that ended a moment ago.
- **No room** answers `job_capacity`, with a time to wait. Nothing waits then and nothing is recorded, so the code is `NoEffect`.
- **Mark the start `Keyed`** when a second run has an effect that somebody acts on, such as a restart. Save the job's record and the kept answer in one transaction. A scan that only reads again needs no key.

A client sends a start with a key again by itself after a lost answer, and gets the same receipt ([Sending a write again](concepts/resend.md)). It never sends one without a key again. It reads `jobs.list` first, and says that it is not certain what became of the start when it finds no job that fits. It never starts anew because a wait is over: a new run is a person's decision.

## Who sees a job, and who stops one

- **A job of a kind that the caller may not read is not there:** no list counts it, and its id answers `job_unknown`, like one that does not exist.
- **A list that is asked for such a kind is refused as a whole,** with the code your guard uses. Otherwise a page would say "no jobs" where there are some.
- **Only the owner stops a job, or whoever may manage them all.** Anybody else gets `job_not_owned`. The owner is one sign-in or one key, so the same person on another device is not the owner. Let no page promise "your own jobs".

## Stopping one

A cancel is a request. The job stops at the next place where it can, so the answer shows it as still running.

- Show "cancelled" only when the job has ended as `cancelled`.
- A job that is just saving its result answers `job_committing`, with a short wait. It ends with its result.
- One that has ended answers `job_not_cancellable`.

## After a restart

Work that the end of your app cut off is shown as `interrupted`, with the time. It is never "running" for good. If it had an effect outside your app, such as a file that was moved, look at what is there before you start it again ([2.3](app-api-layer.md#23-commit-an-outside-writes-intent-before-dispatch)).

## Watching one

Name one [live list](live-lists.md) in the `Changes` of `jobs.list` and `jobs.get`, and call `Moved` for it when a job begins, ends or changes its state. Progress changes far more often: call it for progress at most once a second. A page then reads the job again.

## The codes

| Code | Status | When |
| --- | --- | --- |
| `job_unknown` | 404 | No job has this id, or not for this caller |
| `job_running` | 409 | One that covers this kind and scope is queued or running |
| `job_recent` | 429, with the time left | One ended a moment ago |
| `job_capacity` | 503, with a wait | Nothing can wait any more |
| `job_not_owned` | 403 | The caller did not start it and may not manage all |
| `job_committing` | 409, with a wait | It is saving its result |
| `job_not_cancellable` | 409 | There is nothing left to stop |

Each of them is `NoEffect`. `store_unavailable`, `store_full` and `outcome_unknown` are httpwire's own.
