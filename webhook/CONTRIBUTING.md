# Contributing to webhook

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, synced files and checks apply here.

## Scope

A new service is a new file in `templates/`, never Go code for one service. If a service needs something no file can say, open an issue first.

## Rules

- A new template needs its request in `testdata/requests/`. Write it from the service's own documentation, then compare: `UPDATE_GOLDEN=1 go test -run TestShipped_requests` writes what the code makes.
- Add the template's sealed fields to `TestShipped_sealedStaysSealed`. A field that is out never turns from sealed to plain, and its `id` never changes.
- The rules in [Template files](docs/templates.md) are part of the form. A change to one of them breaks files that people wrote.
- A new `Reason` or `ProblemReason` is added to the lists, and none is taken away.
- No error, preview or result may hold what a person typed or a service answered. `TestSend_errorsHoldNothing` and `TestShipped_previewCoversSecrets` hold this.
