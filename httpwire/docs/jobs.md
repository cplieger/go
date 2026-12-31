# Jobs over the API

A job is work that goes on after its request was answered, such as a scan. Your app runs its jobs and keeps their records itself. This page says what their calls look like, so that one client and one set of screens fit every app.

- A **kind** names what a job does, such as `scan`.
- A **scope** is what it covers, such as one source, or everything.
- Its **owner** is the credential that started it: `PrincipalOf(ctx).Credential()`. A job that a timer started has none.

Give the job `httpwire.Detached(ctx)`, where `ctx` is that of the call that starts it. It does not end with the request, and still knows who began it.

## The words for its state

Every app uses these nine words, for its backups too, so that one page and one script read them all.

| Word | What it says |
| --- | --- |
| `queued` | It waits for its turn |
| `running` | It is at work |
| `ending` | Somebody has asked it to stop, or it is saving its result |
| `succeeded` | It has done all of it |
| `partial` | It has done some of it, and some has failed. The job says how much of each |
| `failed` | It has done nothing that lasts |
| `cancelled` | A person or a program has stopped it |
| `interrupted` | The end of your app has cut it off, and what it had done by then is known |
| `unknown` | It was cut off while it did something outside your app, and nobody can tell whether that happened |

The last six are ends, and a job that has one never changes again.

## The calls

| Call | Address | What it answers |
| --- | --- | --- |
| `jobs.list` | `GET /jobs` | The jobs that are `queued`, `running` or `ending`, and those that have ended lately, a page at a time |
| `jobs.get` | `GET /jobs/{id}` | One job: its state, its progress, and how it ended |
| `jobs.history` | `GET /jobs/history` | The ended jobs, newest first. Leave it out if you keep none, or if your activity log shows them |
| `jobs.cancel` | `POST /jobs/{id}/cancel` | The job after somebody asked it to stop |
| one start for each kind | your own, such as `POST /library/scan` | 202 and the job's receipt |

`jobs.list` and `jobs.history` take `kind`, once or more often. Without it they answer every kind that the caller may read.

## Starting one

- **A start answers 202 with a receipt:** the job's id, kind, scope and state, and nothing that changes later. The client then reads `jobs.get`.
- **Whoever asks for work that is there already gets the number of that job,** with `already: true` in the receipt. It is no error: the page says "it was there already" and shows the job. Look in this order, in one transaction with the new job:
  1. A job for the same work waits: it is that one. If a person asks and the clock had started it, it moves to the front.
  2. One runs, and nothing has changed since it began: it is that one.
  3. One runs, and something has changed since, such as a new file in its folder, or it is `ending`: a new job waits behind it. Whoever asks next finds that one by the first line, so two never wait for the same.
- **A full check covers a quick one,** for example, so name the kinds that cover another.
- **Whoever may start a kind may read it too.** Give both rights together, or a receipt would show a job that `jobs.get` hides from them.
- **Too soon after the last one** answers `job_recent`, with the time from which on it is worth it. It keeps a second press, or a second person, from repeating work that ended a moment ago.
- **A full line** answers `queue_full` with 429 and a time to wait. Nothing is recorded then, so the code is `NoEffect`.
- **What a person asks for is next.** It goes before what the clock has started, and the job shows its place in the line.
- **Mark the start `Keyed`** when a second run has an effect that somebody acts on, such as a restart. Save the job's record and the kept answer in one transaction. A scan that only reads again needs no key.

A client sends a start with a key again by itself after a lost answer, and gets the same receipt ([Sending a write again](concepts/resend.md)). It never sends one without a key again. It reads `jobs.list` first and shows what is there. When no job fits, or the one that does began before the start was sent, it says that it is not certain what became of the start. It never starts anew because a wait is over: a new run is a person's decision.

## Who sees a job, and who stops one

- **A job of a kind that the caller may not read is not there:** no list counts it, and its id answers `job_unknown`, like one that does not exist.
- **A list that is asked for such a kind is refused as a whole,** with the code your guard uses. Otherwise a page would say "no jobs" where there are some.
- **Only the owner stops a job, or whoever may manage them all.** Anybody else gets `job_not_owned`. The owner is one sign-in or one key, so the same person on another device is not the owner. Let no page promise "your own jobs".

## Stopping one

A cancel is a request, and a running job stops at the next place where it can. Show "cancelled" only when the job has ended as `cancelled`.

| The job is | A cancel answers |
| --- | --- |
| `queued` | 200 with the job, which is `cancelled` at once |
| `running` | 200 with the job, which is `ending` |
| `ending`, and somebody has asked it to stop | 200 with the job as it is |
| `ending`, since it is saving its result, and nobody has asked | `job_committing`, with a short wait. It ends with its result |
| `cancelled` | 200 with the job as it is: the same wish twice is no error |
| ended in another way | `job_not_cancellable` |

## After a restart

Every job that was `queued`, `running` or `ending` when your app ended is `interrupted`, with the time, but for one whose outcome is `unknown`. It is never "running" for good, and it stays in the list. If your app takes its waiting work up again after a start, that job is `queued` as before, under its old number, and not `interrupted`. Say on your page which of the two it does. What the clock or your app itself has started comes again as a new job. A person starts their own work again when they still want it.

Start only what is due, 30 seconds after your app is up. The time at which a large job has ended is stored, also when it failed, so a restart does not begin it anew. If a job had an effect outside your app, such as a file that was moved, look at what is there before you start it again ([2.3](app-api-layer.md#23-commit-an-outside-writes-intent-before-dispatch)).

## Watching one

Name one [live list](live-lists.md) in the `Changes` of `jobs.list` and `jobs.get`, and call `Moved` for it when a job begins, ends or changes its state. Progress changes far more often: call it for progress at most once a second. A page then reads the job again.

## The codes

| Code | Status | When |
| --- | --- | --- |
| `job_unknown` | 404 | No job has this id, or not for this caller |
| `job_recent` | 429, with the time left | One ended a moment ago |
| `queue_full` | 429, with a wait | The line is full |
| `job_not_owned` | 403 | The caller did not start it and may not manage all |
| `job_committing` | 409, with a wait | It is saving its result |
| `job_not_cancellable` | 409 | There is nothing left to stop |

Each of them is `NoEffect`. `store_unavailable`, `store_full` and `outcome_unknown` are httpwire's own.
