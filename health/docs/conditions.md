# Conditions

This page is for a Go developer whose app serves conditions. Conditions are the problems and warnings its API returns and its UI shows in the header status. The page covers the wire shape, the code list and the tests that hold derived conditions to it. It also covers the `<prefix>_condition{code, id}` metric family, the lines in the log and the API row that publishes the list.

health gives the shared part only. Your app writes the one function that derives its conditions at read time from its own state, and stores none. `/healthz` never asks for them: it must answer while a store will not open. It can go by what the last look has left in memory, as [What turns the container red](#what-turns-the-container-red) says.

## The wire shape

A `health.Condition` is the JSON every app serves:

```json
{"code":"store_full","id":"","level":"problem","since":"2026-12-10T09:00:00Z","facts":{"in_use_bytes":943718400,"max_bytes":1073741824}}
```

- `code` is the kind, a name from your `Codes`.
- `id` is the instance, such as a connection's id. It is `""` for a code with no subject. It becomes a metric label value, so it holds an opaque id or a reason code, never text a user wrote.
- `level` is `problem` or `warning`, always the code's own level.
- `since` is when the condition began. `seen`, the last earlier observation, is left out when zero. Both are RFC 3339 in UTC with whole seconds.
- `facts` holds typed values, and is left out when the condition carries none.

A condition carries no words, no link and no urgency. The client words each code, and urgency belongs to the code.

### Facts

A fact is a number, a text or an instant. Set facts only through the setters, which allocate the map on first use, so a zero `Condition` is ready:

```go
c := health.Condition{Code: "store_full", Level: health.LevelProblem, Since: since}
c.Facts.SetNumber("in_use_bytes", float64(st.InUse))
c.Facts.SetNumber("max_bytes", float64(st.Max))
```

- `SetNumber` writes a JSON number. For NaN or an infinity, which JSON cannot carry, it deletes the fact instead, so no earlier value survives.
- `SetText` writes a `Text` as a JSON string.
- `SetInstant` writes RFC 3339 in UTC, truncated to whole seconds.

`Number`, `Text` and `Instant` read a fact back, and answer `false` when it is absent or of another kind. A number is a `float64`, exact up to 2^53.

A fact's name carries its unit: `_bytes`, `_ms`, `_count` or `_ratio` for a number, `_at` for an instant, and none of these for a text. The set is closed and grows only in a health release.

A fact is one of two sorts, and its `FactSpec` says which. Most facts describe the instance and stay put while it stands, like `store_full`'s `max_bytes`. A reading moves while the condition stands, like its `in_use_bytes` or a connection's `last_error_at`. Mark one with `Reading: true` in its `FactSpec`.

A change in a reading is not a new state of the condition. A reader that notifies someone of a change skips it, and a status screen can show it live. `Validate` adds no rule for `Reading`, because only the code that declares a fact knows whether it moves.

## The code list

`health.Codes` is your app's closed list of codes. Every reader takes it from the same value: your derive tests, the metric family's seeding, the API's code row and the generated client's enum.

With a generated client, write each name once as a constant of your own type, and build the list from those constants:

```go
// internal/status
type ConditionCode string

const (
	CodeStoreFull    ConditionCode = "store_full"
	CodeExportFailed ConditionCode = "export_failed"
)

var Codes = health.Codes{
	{
		Name: string(CodeStoreFull), Level: health.LevelProblem, Urgent: true,
		Facts: []health.FactSpec{
			{Name: "in_use_bytes", Kind: health.FactNumber, Reading: true, Meaning: "Bytes the store holds."},
			{Name: "max_bytes", Kind: health.FactNumber, Meaning: "The size the store may not pass."},
		},
		Meaning: "The store is full and refuses writes.",
	},
	{
		Name: string(CodeExportFailed), Level: health.LevelWarning,
		Facts: []health.FactSpec{
			{Name: "last_passed_at", Kind: health.FactInstant, Optional: true, Meaning: "The newest export that passed."},
		},
		Meaning: "The newest scheduled export failed or could not run.",
	},
}

func (ConditionCode) Values() []string    { return Codes.Names() }
func (ConditionCode) Open() bool          { return true } // an older client keeps a newer code
func (ConditionCode) Bytes() (lo, hi int) { return 1, 64 }
```

httpwire's row `status.get` asks for this type ([its guide](../../httpwire/docs/binder.md#what-is-wrong-with-the-app-now)). An app without that row declares none: its names are plain string constants.

A `Code` declares:

- `Name`: snake case, stable. A new name is a release-note line.
- `Subject`: what an instance is (`"connection"`, `"owner"`), or `""` for a code with no instance.
- `Level`: the one level every instance stands at. A state an alert must tell apart by level is two codes, because the metric family carries no level label.
- `Urgent`: the code reaches every screen.
- `Seen`: instances may carry `seen`.
- `Facts`: one `FactSpec` per fact, with its `Kind` and its `Meaning`. A text fact may add a closed `Values` set. `Optional` marks a fact that can have no value yet, and `Reading` marks a fact whose value moves while the condition stands.
- `Meaning`: one sentence for the API reference, not for the UI.

A library that owns codes exports them as a `health.Codes` of its own, and your app appends it to its list with `slices.Concat`. A shared code such as `health.DataReachWide()` can then sit in both lists. `Validate` admits the repeat when it is equal to the earlier code in every field, facts and `Values` included, and `Names` and `Series` read it once.

## Condition ids

Every condition id is 1 to 128 bytes of lowercase ASCII letters, digits, `.`, `_`, `:` and `-`, and the empty id is never one. `health.ValidID(id)` reports whether `id` is one. An id is a fixed name, such as `github` or `data_dir:folder`, never a path or a user's value. When a setting names the ids your conditions carry, check each one with `ValidID` where the setting is read, and refuse the setting with its fix named, so a bad id fails start instead of reaching a condition.

`Series` emits an id outside the grammar that reaches it anyway as the id `INVALID` and logs a WARN, as [The metric family](#the-metric-family) states. `INVALID` is outside the grammar itself, so every valid id keeps its own series, and the bad ids of one code share its one `INVALID` series.

## The shared data_reach_wide code

`health.DataReachWide()` is the one code for a data path that principals other than its owner can reach, or whose reach cannot be proven. Every library derives it for its own data paths and every app for its own data folders, so one status page never shows two kinds for this fault. Each call returns a fresh `Code`, so changing one answer leaves the next unchanged.

It has the subject `path` and the level `warning`. It is not urgent and keeps no `seen`. It never blocks a start or an open, because whether the reach is acceptable is the operator's call. Its two text facts have closed `Values`, and neither is a reading, so a change in reach is a new state of the condition:

- `path_kind` is the kind of data path: `folder` (an app's data folder), `directory` (a store's private directory), `lock` (its lock file), `data` (its data file) or `export` (an export folder).
- `grant` is the widest grant beyond the owner. It is `group` or `other` for mode bits, `acl_user`, `acl_group` or `acl_everyone` for an access-control entry, or `unproven` when the reach cannot be established, for any path kind. Within the mode family, other is wider than group. Within the ACL family, acl_everyone is wider than acl_group, which is wider than acl_user. `unproven` is wider than every other grant. The two families never meet in one answer, so a mix reads as unproven. A filesafe `Reach` maps to these values as filesafe's [key material and data](../../core/filesafe/docs/file-modes.md#key-material-and-data) section states.

Neither fact holds a path or a principal's name. The `id` tells one path from another, and it is a fixed name you choose, never a filesystem path. Like every condition id it passes `ValidID` (see [Condition ids](#condition-ids)), so `/` is refused. Use `data_dir:folder` for an app's data folder, or `store:<name>:<path_kind>` for each path of a named store:

```go
var Codes = slices.Concat(store.Codes(), health.Codes{health.DataReachWide()})

c := health.Condition{Code: "data_reach_wide", ID: "data_dir:folder", Level: health.LevelWarning, Since: since}
c.Facts.SetText("path_kind", "folder")
c.Facts.SetText("grant", "other")
```

## The shared codes of the key file

`health.KeyFileMissing()` is the one code for a key file that is gone while something sealed with its key is still stored, such as the password of another service. It is a `problem` without a subject. Its text fact `path` says where the file has to be, so a person can put it back.

A key file that is not there can mean three things, so ask your store before you make a key:

| Sealed values in the store | What it is | What your app does |
| --- | --- | --- |
| none, in a store that was just made or has never held one | a first start | makes the key |
| some | a lost key file | makes no key, raises this condition and goes on without these values |
| the store cannot be asked | not known | makes no key, and shows the store's own condition |

With [`sealed`](../../core/sealed/docs/key-file.md), the key file is not there when `OpenKeyFile` returns no error and its `Sealer` has no current key in `KeyIDs`. Any error of `OpenKeyFile` is another fault, such as a file of another user or a second program that holds it: the file can be there, so do not raise this condition for it. A `Sealer` answers `ErrNoKey` in both cases, so do not go by that.

```go
keys, err := sealed.OpenKeyFile(ctx, keyPath, opts...)
if err == nil && keys.Sealer().KeyIDs().Current == "" && sealedValues > 0 {
	c := health.Condition{Code: "key_file_missing", Level: health.LevelProblem, Since: since}
	c.Facts.SetText("path", health.Text(keyPath))
}
```

`health.KeyFileForeign()` is the code `key_file_foreign`, for a key file that is there and holds another key, such as that of another installation. It has the same level and the same fact. Nothing stored opens then, and without this condition the app looks healthy. A sealed value does not name its key, so keep the id of the key you seal with beside the values: `KeyIDs().Current`, which is no secret. When it is neither the `Current` nor the `Previous` id at the start, the key file is a foreign one. Write the new id after each rotation.

Two ways lead out of both:

- **The right file is put back,** with the app stopped. The condition stays until the next start, since the app holds no key before.
- **It is lost for good,** and a person says so. Call `Create`, and then tell your store that the new key counts from now on, as `Set.NewKey` of sqlitestore does. The person enters the passwords again. Leave the old sealed values where they are, since they open again when the old key file is found after all. Do both under one lock, and look first whether the key is still missing: a second click would otherwise begin anew.

`health.KeyFileOlder()` is the code `key_file_older`, for a copy of the right key file that was made before the key was changed. `key_file_foreign` would say "of another installation", and the person looks in the wrong place. It is a `problem`, urgent, with the facts `path` and `later_key_at`, the day of the key that is needed. Its sentence has two ways out: put the newer file in its place, or go on with this one, by your app's command for a new key such as `app admin new-key`, and type in again what was saved since. [`sqlitestore`](../../sqlitestore/docs/key.md) knows it: `Newer` of `Set.CheckKey` is that day.

`health.KeyFileUnusable()` is the code `key_file_unusable`, for a key file that lies at its path and that your app cannot read a key out of. Without it the app says nothing, or `key_file_missing`, and a person who has just put the file back is told to put it back. It is a `problem`, urgent, with the facts `path` and `reason`. Each reason asks for another step, so give each its own sentence:

| `reason` | What is wrong | What helps |
| --- | --- | --- |
| `damaged` | The file holds no key, as an empty one | The right file from a backup |
| `wrong_owner` | The file, its folder or the lock file beside it belongs to another user than your app's, as a copy that root has made | `chown` to the app's user, for the folder and all in it |
| `no_access` | Your app may not read the file, or may not write in its folder | The permissions of both |
| `other` | Anything else, such as another program that holds the file, or a disk that fails | The line in the log |

Raise it for an error of `OpenKeyFile`. `UnusableReason(err)` of [`sealed`](../../core/sealed/docs/key-file.md) gives the word.

`health.KeyFileGone()` is the code `key_file_gone`, for a key file that went away while the app runs: somebody deleted its folder, or a disk went. **It asks for the opposite of `key_file_missing`.** The key is still in memory, and a restart loses it for good. So its words begin with that: write the file again before the app stops. It is a `problem` with the fact `path`, and urgent, so it reaches every screen.

`KeyFile.InPlace` of [`sealed`](../../core/sealed/docs/key-file.md) finds it. Ask it as often as your other conditions, and raise this one while the answer matches `sealed.ErrKeyFileGone`. Offer `KeyFile.PutBack` beside it, and never raise `key_file_missing` for it.

## Testing derived conditions

Call `Validate` once in a test. It checks the list itself and returns every problem joined. It wants:

- Names that match `^[a-z][a-z0-9]*(_[a-z0-9]+)*$`, so `http_5xx` passes and `5xx_http`, `store__full` and `store-full` fail.
- Unique names. A repeat passes only when it is equal to the earlier code in every field, and the error for an unequal one names both positions.
- A level of `problem` or `warning`.
- A `Meaning` on every code and fact.
- A known fact kind, with the unit suffix of that kind.
- `Values` only on a text fact.

```go
func TestCodes(t *testing.T) {
	if err := status.Codes.Validate(); err != nil {
		t.Fatal(err)
	}
}
```

Run every condition your derive tests produce through `Check`. It refuses:

- An unknown code.
- An `id` set on a code with no subject, or missing on one with a subject.
- An `id` that is not a `ValidID`, on a code with a subject. A code with no subject takes no `id`, so its empty `id` is the one Check expects.
- A level other than the code's.
- A zero `since`, or a `seen` on a code that keeps none.
- A `since` or `seen` not in UTC with whole seconds.
- A required fact missing, an undeclared fact or a fact of the wrong kind.
- An instant fact that is not an RFC 3339 string in UTC.
- A text outside its `Values`.

Its errors name the code and the fact, never an `id` or a fact's value. A production derive function does not call `Check`: a mismatch is a programming fault your tests catch.

`health/testdata/conditions.golden.json` holds a list of codes and the conditions built from them, including one whose code the list does not hold. A client test can read the same bytes from the directory `go list -m -f '{{.Dir}}' github.com/cplieger/go/health/v2` prints. Such a test shows that a client meeting a code it does not know still shows a visible problem.

## What nobody can judge now

When a store goes away while your app runs, its own conditions can no longer be asked: whether it is full, for example. They are missing from your list then, and without a word the problem looks solved in the worst moment. The alert that fires over it ends.

`health.LastKnown` keeps such conditions. Put it into the one function that derives your conditions, so the status page, the metric family and the log say the same:

```go
var known health.LastKnown // one for the app

func (s *Status) Conditions(ctx context.Context) []health.Condition {
	active, unknown := s.look(ctx) // store_gone is in active, and store_full in unknown
	return known.Fill(active, unknown...)
}
```

- Name each code that the lost source can hold, a code it shares with another source too. `sqlitestore` tells you its own in `State.Unasked`.
- Every condition of such a code stays with the facts it had, also one of another source, until a call no longer names the code. One that begins is there at once.
- Put a condition into your list that says what went away. Its text is what helps, and the others stand beside it. That is for a source that goes away while your app runs: an app whose data folder is missing at its start does not start.
- What is kept is in memory. After a restart the codes that nobody can ask are not in the list.

## What turns the container red

Docker shows one thing of an app, healthy or not. Keep it for the machine the app runs on, where somebody has to look at disks and mounts:

| What is wrong | `/healthz` |
| --- | --- |
| The app cannot write to a folder it needs: the disk is full, the folder went away, the right is missing | 503, and the app goes on |
| Its own data or its key file does not open | 503, and the app says what helps |
| A work loop has stopped | 503, by [`Loops`](status.md#several-work-loops) |
| Another service is away or refuses a key, a setting is wrong | 200. The page of the app, its log and its alerts say it |

Set `Unhealthy` in each condition of the first two rows where you make it. Then add the checks of your [`ConditionLog`](#the-log), here `said`, to those you have:

```go
// In the loop that looks at your conditions:
if !folderIsThere() {
	active = append(active, health.Condition{Code: "store_gone", Level: health.LevelProblem, Since: since, Unhealthy: true})
}
said.Record(active)

// Where you wire /healthz:
checks := []health.Check{
	{Signal: st, Reason: "the app is starting or stopping"},
}
mux.Handle("GET /healthz", health.CheckHandler(append(checks, said.Checks()...)...))
```

There is one check for each code of your list. Its reason is the name of the code and the sentence that your `Detail` has for it, so whoever sees a red container reads what helps: `503 {"status":"unhealthy","reasons":["store_gone: The data folder is gone. Mount it again."]}`. Docker's health log has the name alone. `/healthz` answers everybody, so the sentence holds no path, host or name of this installation.

- **The checks read memory alone,** what the last `Record` saw. Before the first one all of them pass, so let `st` count the app as starting until then, or a key file that is missing at the start shows green for a while. A condition that [nobody can judge now](#what-nobody-can-judge-now) keeps its mark. Give the loop that calls `Record` a place in [`Loops`](status.md#several-work-loops): when it hangs, these checks keep their last answer, and only the loop is late.
- **The mark is on the condition and not on its code,** since one code can be both. A backup folder that is away at night is no fault while no backup is due. It is one when a backup could not be written.
- **Four codes of the key file need no mark:** `key_file_missing`, `key_file_foreign`, `key_file_older` and `key_file_unusable`. With `key_file_gone` the app still has the key and reads all it has stored. A restart would lose the key, so this one stays 200.
- **A library can set the mark** in the conditions it gives you.
- **In an app without a port,** give the `Signal` of each check to `LoopsOptions.Also`.

Three things to tell the people who run your app:

- Traefik's Docker provider sends nobody to a container that is unhealthy. While the app is red, its page opens by its own port.
- On Kubernetes, `/healthz` is no address for a liveness probe, since that one restarts the app, and a full disk is no reason for it. A `tcpSocket` probe on the port is enough there. `GET /readyz` is for the readiness probe.
- A tool that restarts each red container ends an app which could have gone on. When the key file went away together with the folder, such a restart loses the key for good.

## The metric family

`Series` turns the derived conditions into the series of `<prefix>_condition{code, id}`, every code seeded at 0:

- A code with no subject yields one series with `id=""`, whatever `id` an active condition of it carries.
- A code with a subject yields one series per id your read lists as configured for that subject. So a configured item's series sits at 0, and disappears when the item goes. With no configured id and no active condition, the code yields no series.
- An active condition is emitted at 1, even when its id is not configured.
- A condition whose code is not in the list is dropped.
- On a code with a subject, an id that is not a `ValidID`, configured or active, is emitted as the id `INVALID`, and the call logs `health.series.invalid_id` at WARN once for each code that had one, with the attribute `code` and never the id. `Check` in your tests catches such an id in a derived condition, and `ValidID` at your setting's read catches it in a configured one.

The result is sorted by code, then id, with one entry per pair. Prometheus drops a label whose value is empty, so there a code with no subject has no `id` label.

The collector is your app's, in `internal/obs`, written against `github.com/cplieger/go/measure/v3`. Your read returns the conditions and the configured ids by subject. It also returns an error when the read itself failed, which makes measure serve the last good run again:

```go
func ConditionCollector(codes health.Codes, read func(context.Context) ([]health.Condition, map[string][]string, error)) *measure.Collector {
	conditionDesc := measure.NewGaugeDesc("condition",
		"1 while the condition with this code and instance id is active, 0 otherwise.",
		measure.UnitNone, []string{"code", "id"})
	return measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
		active, configured, err := read(ctx)
		if err != nil {
			return err
		}
		for _, s := range codes.Series(active, configured) {
			v := 0.0
			if s.Active {
				v = 1
			}
			e.Emit(conditionDesc, v, s.Code, s.ID)
		}
		return nil
	}, conditionDesc)
}
```

A desc belongs to the one collector that adopts it, so call this once per registry you build. Read from the same derive function the status endpoint reads, so the header and the alert rules never disagree. A store that will not open is not a read failure. The derive function returns that store's own condition, so it reads 1 while the store recovers.

## The log

`health.NewConditionLog` writes your conditions into the app's log, so somebody who reads the log sees what is wrong, and an alert rule over it can fire. Make one at the start, and hand it everything that is wrong each time you derive your conditions:

```go
said, err := health.NewConditionLog(status.Codes, health.ConditionLogOptions{Logger: log, Detail: status.Detail})
if err != nil {
	return err
}
// in the loop that derives the conditions
active, err := derive(ctx)
if err != nil {
	said.Record([]health.Condition{storeUnreadable}, status.Codes.Names()...)
	return err
}
said.Record(active)
```

Call `Record` from the one loop that derives your conditions, since two calls at once could write an end before its begin. Call it for the first time when your app has started. A look before that finds faults that are none, such as a machine that had no time to connect yet, and every start would write them at ERROR. It writes a line only for what is new since the call before:

| Line | Level | When |
| --- | --- | --- |
| `condition.state.began` | ERROR for a problem, WARN for a warning | The condition is there for the first time. After a restart each one that stands begins once more. |
| `condition.state.changed` | the same | One of its facts changed. A fact with `Reading: true` moves by itself, so it never counts. |
| `condition.state.ended` | INFO | The condition is gone. |
| `condition.state.stands` | as for its begin | The condition still stands, every `Repeat`. Without a `Repeat` there is no such line. |

Each line has the same fields:

- `code` and `id`, the same two as the labels of the metric family, so an alert reads alike over both. A code with no subject has an empty `id`, and an id that is not a `ValidID` is written as `INVALID`.
- `condition_level`, which is `problem` or `warning`. The line's own level says it for all but an end.
- `standing`, which is 1, and 0 in the line of an end.
- `stood_seconds`, counted from the condition's `since`. A condition with a zero `since` counts from the first call that had it, so after a restart from there.
- `detail`, the sentence your `Detail` answers for the code: what it means for a person, or what helps.
- `facts`, a group with each fact by its name. The text handler writes them as `facts.max_bytes=1073741824`.

### What could not be asked

A code that nobody could ask this time is not over. When a store cannot be read, its own conditions are missing from your list, and without a word the log would say that all is well in the worst moment. With [`LastKnown`](#what-nobody-can-judge-now) in the function that derives your conditions they are in the list, and you have nothing to do here. Without it, name such codes after the list. A condition of theirs that is not in the list then stays as it was. With a `Repeat` it is still repeated, or an alert over the log would end while nobody can ask. One that is in the list counts as usual.

### A sentence for each code

Hold `Detail` to your list in a test, so that a code a library adds with an update does not reach the log without a sentence:

```go
func TestEachConditionHasASentence(t *testing.T) {
	healthtest.CheckDetail(t, status.Codes, status.Detail)
}
```

### Alert rules over the log

An app that also ships rules for people who collect logs alone sets `Repeat: 10 * time.Minute`. A rule reads the newest `standing` of each condition in its range:

```logql
last_over_time(
  {service_name="my-app"} |= `"msg":"condition.state.` |= `"condition_level":"problem"`
    | json code="code", id="id", standing="standing" | unwrap standing [25m]
) by (code, id) > 0
```

That is for lines in JSON. For lines in text it is:

```logql
last_over_time(
  {service_name="my-app"} |= `msg=condition.state.` |= `condition_level=problem`
    | logfmt | unwrap standing [25m]
) by (code, id) > 0
```

Leave `logfmt` without names there. With `logfmt code, id, standing` Loki 3.7.11 stops at the first of the three, and the rule never fires. The level is a filter on the line, so Loki parses only the lines that count.

`Repeat` and the range belong together, and `Record` repeats a line only when it is called, so call it more often than that. The range holds at least two repeats and some room, so a line that is lost ends no alert: 10 minutes go with a range of 25. When the app stops, the alert ends with the range, so a rule of its own has to notice that.

Three things to know about the rule:

- A restart that puts things right ends the alert only with its range, up to 25 minutes later, since the new process has nothing to end. Say so on your page, or the person looks for a second fault.
- It works at every level that lets the begin through: `error` for problems, `warn` for warnings too. Only above `info` is the line of an end missing, and the alert ends with its range then.
- One copy of the app writes the lines. With several, add the label that tells them apart to `by`, or the end in one ends the alert of another.

If your app also has an alert on everything it logs at ERROR, leave `condition.state.began`, `condition.state.changed` and `condition.state.stands` out of it. These have the alert above.

## Publishing the code list

Serve your `Codes` value as it is, as the JSON answer of the custom method `status.codes.all` at `GET <prefix>/status/codes/all`, beside the status read `status.get`, with the same access and no caching. It is not a `get` row, because httpwire refuses a `get` whose answer is a list such as `Codes`, as its [migrating guide](../../httpwire/docs/migrating.md#a-get-answers-one-resource) states. A client built before a code existed then still learns, at run time, its level, urgency and facts.

Register your code type with `wiregen.StringEnum[status.ConditionCode]()`. Its `Values` method returns `Codes.Names()`, so the generated client's union and `ENUM_VALUES.ConditionCode` hold exactly the list's names, in its order. Register the library's two wire enums the same way, `wiregen.StringEnum[health.Level]()` and `wiregen.StringEnum[health.FactKind]()`. Their `Values` methods list their constants, so the client types `level` and a fact's `kind` as unions instead of plain strings.

In the answer of `status.get`, `code` has your type. Its `Open` lets an older client read a newer code: the client's type takes any string, and `ENUM_VALUES.ConditionCode` has the listed ones. `Code.Name` in the code list stays a plain string. The client words a known code in an exhaustive switch over the listed ones. It shows an unknown one as a visible problem, ranked by the code row's `level` and `urgent`.
