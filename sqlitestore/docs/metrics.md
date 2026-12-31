# Metrics

This page lists the figures of the store and its backups for the `/metrics` page of your app. It is for the developer of an app that uses [`measure`](https://pkg.go.dev/github.com/cplieger/go/measure/v3).

Register both collectors once, at your start:

```go
registry.MustRegister(sqlitestore.Metrics(app.store), backups.Metrics())
```

`app.store` returns the store as it is open now, or `nil`. The names begin with the prefix of your registry, `notes` in this page. `file` is the name of a file in your `Config`.

What is wrong with the store is not here. Your app has it as [conditions](conditions.md), and they are the better base for an alert.

## The store

| Name | Type | What it is |
| --- | --- | --- |
| `notes_store_file_bytes{file}` | gauge | the size of the file with what its log still holds |
| `notes_store_unused_bytes{file}` | gauge | the room of deleted rows inside the file, which new rows use again |
| `notes_store_max_bytes{file}` | gauge | the limit of the file. A file without one has no sample |
| `notes_store_log_bytes{file}` | gauge | the size of SQLite's log beside the file |
| `notes_store_disk_free_bytes` | gauge | the room left on the disk of the store |
| `notes_store_saves_total{file, result}` | counter | saves, since the store was opened. `saved` are on the disk, `failed` were refused by SQLite or the disk, and `refused` by your app, a rule of a table or the caller |

How much of the limit is in use:

```promql
(notes_store_file_bytes - notes_store_unused_bytes) / notes_store_max_bytes
```

The limit is the one of `DB.Limit`. SQLite then refuses everything that needs more room, a deletion too when it needs some. An app that wants to go on with deletions refuses new rows itself, and names its own limit with `DB.SoftLimit`. The figures and the conditions go by that one then.

## The backups

| Name | Type | What it is |
| --- | --- | --- |
| `notes_backup_last_success_timestamp_seconds{file}` | gauge | when the last good backup was made, `0` before any |
| `notes_backup_failures_total{file}` | counter | tries that failed, since the start of your app |
| `notes_backup_deadline_timestamp_seconds` | gauge | by when the next nightly backup has to have ended, `0` while there are none |
| `notes_backup_enabled` | gauge | `1` while nightly backups are on |

A file that keeps no backups has no samples. The deadline moves when a nightly run has ended, good or not, when your app starts, and when the hour changes. Time that goes by never moves it. So this rule finds nights that no longer run at all, and stays until one has ended:

```promql
notes_backup_deadline_timestamp_seconds > 0 and time() > notes_backup_deadline_timestamp_seconds
```
