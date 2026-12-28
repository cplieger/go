# Contributing to sqlitestore

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, synced files and checks apply here.

## Scope

A function goes in when two apps need it and plain SQL cannot do it. Lists, pages, old rows, counts and schedules stay in the apps.

## Rules

- Every change of a file on the disk is followed by a sync that has to succeed, and the order of the syncs is part of the design. Say in a comment what a cut before each of them leaves.
- Nothing opens a database file beside SQLite while a connection is open. Closing a second handle drops SQLite's locks. The log is not locked.
- No error text holds a path or a stored value.
- A new kind of table goes into `kinds` in `backup_test.go`, so that a backup and a restore of it are tested.

## Checks

The power-cut tests record what the library does to its folder with `strace`. From that they build the states a power cut can leave. They open each one and look for saves that are gone. They run only when you ask for them, and take from minutes to hours.

```sh
go test -run 'TestPowerCut_(create|saves|update|back|backup|restore)$' -powercut 20 -timeout 60m -v .
go test -run 'TestPowerCut_failingDisk' -powercut 8 -timeout 6h -v .
```

The workflow `Power cuts` runs all of them in parts every week, and on your request when it changes `folder.go`, `change.go`, `set.go`, `conn.go`, `db.go`, `backup.go`, or the version of the driver. Wait for it before you merge.

A call of `noticed` leaves one kind of sync out and has to find the damage. When it does not, the tests have become blind.
