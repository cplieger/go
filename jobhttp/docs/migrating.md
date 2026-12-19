# Upgrading

This page lists, newest first, the steps each change to jobhttp asks of you. To see the steps between two pins, run `git diff jobhttp/v1.0.0-dev.<old>..jobhttp/v1.0.0-dev.<new> -- jobhttp/docs/migrating.md`.

## Adapter needs a record store

### Source

1. Give the executor a `Config.Records` store before you call `Adapter`: it refuses an executor with none, or with a nil pointer as its store, whose job rows failed on their first request.

## A covering job's id only for a reader of every kind

### Wire

1. In `jobs.get`, `jobs.list` and `jobs.history`, a job whose end carries the `covered` reason code has `covered_by`, and that reason a `subject`, only for a caller your read check lets read every kind (`canRead(ctx, "")`). Show a covered end with neither, and the covering job only when they are present.

## queue_full is not NoEffect

### Wire

1. Regenerate your document, client and reference with wiregen: `queue_full`'s `no_effect` becomes `false` in both start operations, since a start refused at the queue bound, or at a proposing kind's proposal bound, of a kind that keeps records, has its record inserted and the scheduler ends it `skipped`. The adapter's own `queue_full` answers still carry a five-second wait.

### Source

1. Answer `queue_full` through `scheduler.ErrQueueFull`, whose entry in the adapter's owner gives that wait. An `*httpwire.Error` of that code with no `RetryAfter` now carries no wait, since the code has no catalog default.

## Built on httpwire v1.0.0-dev.77 and wiregen v3.0.0-dev.73

This change builds on httpwire v1.0.0-dev.77 and wiregen/v3 v3.0.0-dev.73; take those releases' own steps first, from the httpwire and wiregen versions you pin now: `git diff httpwire/<your pin>..httpwire/v1.0.0-dev.77 -- httpwire/docs/migrating.md`, and the same for `wiregen/docs/migrating.md` up to `wiregen/v3.0.0-dev.73`. The jobhttp sections below, from "The guard records job_not_owned" to "Every row lists non_canonical_path", are jobhttp's part of those changes.

### Wire

1. Regenerate your document, client and reference with wiregen. The job rows' entries change by the sections below and by httpwire's shared concept text, so the document's wire version moves.

## The guard records job_not_owned

Take httpwire's own steps for this change, "A guard records the refusals it did not decide" in its `docs/migrating.md`, first (vote 13412, amended by vote 14367).

### Source

1. `jobs.cancel`, `jobs.wake` and `jobs.dismiss` answer `403 job_not_owned` as before, and the binder now hands it to the app's guard's `RefusalAuditor`. If the admin predicate passed to `Adapter` logs a denial as `job_not_owned`, remove that log call once the guard's `Refused` is wired, or the refusal is recorded twice; the rows still call the predicate after a successful job lookup, when the owner test does not settle the request.

## A write's gate must check the table's credential names

Take httpwire's own steps for this change, "A write's gate must check the table's credential names" in its `docs/migrating.md`, first (vote 13227, ruling 15144).

### Testing

1. A test that serves the job rows in process marks each write with `httpserver.WithTestAuthorityCovering(ctx, host, table.CredentialNames())`, in place of `httpserver.WithTestAuthority(ctx, host)`, under which a job write on a table whose `Table.CredentialNames` names a credential now answers `internal_not_run`.

## The document names Wire-Passive

Decided by vote R-1 (ruling 15305).

### Wire

1. Regenerate your document, client and reference with wiregen. httpwire's concepts in them name `Wire-Passive`, so the document's wire version moves.

## Every row lists the gates' codes

### Wire

1. Regenerate your document, client and reference with wiregen. Every job row's error codes gain the codes httpserver's gates answer before any route (`loopback_only`, `auth_https_required`, `forwarded_proto_required`, and `cross_origin_refused` where it was missing), so the document's wire version moves. Build the listener's writers with httpwire's `api.Responder()`, so those refusals carry the API's `Wire-Version`.

## Every row lists non_canonical_path

### Wire

1. Regenerate your document, client and reference with wiregen. Every job row's error codes gain `non_canonical_path`, which httpserver's gates answer in front of every route, so the document's wire version moves.

## Built on httpwire v1.0.0-dev.56 and wiregen v3.0.0-dev.54

This change builds on httpwire v1.0.0-dev.56 and wiregen/v3 v3.0.0-dev.54; take those releases' own steps first.

### Source

1. `jobs.cancel`, `jobs.dismiss`, `jobs.wake` and each start row are write rows, so httpwire's step 17 applies to them: serve them behind httpserver's `HTTPSGate` or `HTTPGate`, and build each port's `GateConfig.CredentialNames`, a `func() httpserver.CredentialNames`, from the credential names of every table it serves, merged with your own names (`table.CredentialNames()`; at an httpwire pin before its change "A table answers its credential names", `api.CredentialNames()`). On a table with a cookie or mutual-TLS scheme, one reached with no gate in front answers `internal_not_run`, and a test that serves them in process marks each request with `httpserver.WithTestAuthority` (from the change "A write's gate must check the table's credential names" on, `httpserver.WithTestAuthorityCovering`).

### Wire

1. Regenerate your document, client and reference with wiregen. The job rows' entries change by httpwire's shared concept text on the envelope, the request id and paging. On a table with a `SchemeMutualTLS` scheme, every write row's union now holds `cross_origin_refused`, which httpserver's gate answers; `jobs.cancel`, `jobs.dismiss`, `jobs.wake` and each start row are among them. The document's wire version moves with these changes.

### Stored state

1. A `jobs.list` or `jobs.history` cursor sealed before the upgrade answers `cursor_invalid`, and the client reads the list again from its first page. After a key rotation every open cursor answers `cursor_invalid` the same way.

## Upgrading to v1.0.0-dev.22

This dev tag describes the job rows' `jobs` area for the API reference. It requires httpwire v1.0.0-dev.49 and wiregen/v3 v3.0.0-dev.48; take those releases' own steps first.

### Source

1. Do not describe the `jobs` area in your `Table.Areas`: the adapter describes it, and `Derive` refuses an area described twice. Describe the areas of your own start rows (`scans` for `scans.start`) there instead.
2. Regenerate with wiregen's `WithReferenceFiles`: the job rows now carry `tags: [jobs]`, and the reference groups them under the adapter's description.

### Wire

None.

### Stored state

None.

## Upgrading to v1.0.0-dev.19

This dev tag serves the job rows as one `httpwire.Adapter`, reads a set of kinds on `jobs.list` and `jobs.history`, and refuses a set naming a kind the caller may not read with `403 auth_forbidden`. It requires httpwire v1.0.0-dev.48, wiregen/v3 v3.0.0-dev.44, httpserver/v3 v3.0.0-dev.29 and scheduler/v3 v3.0.0-dev.10, whose `Executor.Kinds` lists the kinds a partial reader's history reads; take those releases' own steps first.

### Source

1. Replace `jobhttp.Endpoints(read, write, yields)` and `jobhttp.Bindings(ex, admin, canRead, yields)` with one `jobs, err := jobhttp.Adapter(ex, jobhttp.Access{Read: read, Write: write}, admin, canRead)`, and list it on each table that served the job rows as `httpwire.AdapterUse{Adapter: jobs, Mount: [...], Skip: [...]}`, naming each of `jobhttp.RowList`, `RowGet`, `RowHistory`, `RowCancel`, `RowDismiss` and `RowWake` once. The `yields` parameter is gone: put `jobhttp.RowWake` in `Mount` where `yields` was true, and in `Skip` where it was false.
2. Drop the job rows from `Table.Endpoints`, their bindings from `httpwire.New` and `jobhttp.CodeSpecs()` from `httpwire.NewCatalog`: the table's fold brings them in, with the owner that maps scheduler's errors to jobhttp's codes. Keep your start rows in `Endpoints` and their `BindStart` bindings in `New`, on a table that lists the adapter, since a start row answers scheduler's refusals through that owner.
3. Build the adapter in your `go generate` program too, over an executor you build and never run: `Derive` refuses an adapter row with no binding, where `Endpoints` needed no executor.
4. Make sure the table's catalog holds `auth_forbidden`, flagged `PreLookup` as a guard's codes are. `jobs.list` and `jobs.history` list it in their `Codes` in place of httpwire's `not_found`.

### Wire

1. `kind` on `jobs.list` and `jobs.history` is a set: one `kind` parameter per kind (`?kind=scan&kind=batch`), 1 to 32 distinct kinds; their order and repeats change nothing in the answer or its cursors. Each row answers the jobs of every kind in the set, with one exact `total` over it. A single `kind=scan` reads as before; regenerate a generated client, whose `kind` is now a list.
2. A set naming a kind the caller may not read is refused whole with `403 auth_forbidden`, before the store is read, where one named kind the caller may not read answered `404 not_found`. A set naming a readable kind beside an unreadable one is refused too, never cut down to its readable kinds. A client that read `not_found` on either row as "this kind is hidden" reads `auth_forbidden`.
3. A `jobs.history` or `jobs.list` cursor opens with the set of kinds it came from, in any order and with repeats; another set answers `cursor_invalid`.
4. `jobs.history` with no `kind`, for a caller who may read only some kinds, answers the kinds the executor serves that the caller may read, where it answered `400 bad_query` naming `kind`; one who may read none of them gets an empty page. A client that named every readable kind to page the history can drop the `kind` parameters.
5. A document records the job rows' provenance: `x-adapter: jobhttp` on each job row and `adapter: jobhttp` on each of jobhttp's `x-error-codes` entries.

### Stored state

None.
