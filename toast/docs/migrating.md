# Upgrading

This page lists, newest first, the toast changes that need an edit in an app and the edits to make. To see the steps between two pins, run `git diff toast/<old tag>..toast/<new tag> -- toast/docs/migrating.md`, and do them oldest first.

## VerifyProof returns an error in place of a bool

`VerifyProof` now answers `(installation string, err error)`. A header that proves no installation answers `""` and a nil error, as `false` did; a store read that fails answers `""` and its error, where it used to answer `false`.

1. Replace `id, ok := svc.VerifyProof(ctx, account, header)` with `id, err := svc.VerifyProof(ctx, account, header)`.
2. Treat a non-nil `err` as a failed store read: fail the request as you would any other store error. Test `id != ""` where you tested `ok`.

## `Config.Loops` replaces `Config.AddLoop`

These changes ship in `toast/v1.0.0-dev.16`.

1. `Config.AddLoop` is gone. Set `Config.Loops` to your `*health.Loops` (`github.com/cplieger/go/health/v2`) instead, and delete the `AddLoop` closure that copied toast's lease into `health.Lease`. `New` adds toast's six loops to `Loops` itself, with the same ids and leases as before.
2. `toast.Beat` and `toast.Lease` are gone. Code that named them was the `AddLoop` closure; use `*health.Loop` and `health.Lease` where you still need the types.
3. Call `New` before `Loops.Run`, as before. A refused add now reads `toast: Config.Loops:` followed by health's refusal, in place of `toast: AddLoop(<id>): <your error>`, still wrapping `ErrConfig`. A missing `Loops` reads `toast: Config.Loops is nil`. Update a test that matches the old text.

## Moving from github.com/cplieger/toast

toast is back in the `cplieger/go` repository at `github.com/cplieger/go/toast`. `github.com/cplieger/toast` v1.0.0-dev.1 to v1.0.0-dev.5 held the same code under that other path, and it gets no further releases.

1. Replace the import path `github.com/cplieger/toast` with `github.com/cplieger/go/toast` in every import, `toast/toasttest` included, and run `go get github.com/cplieger/go/toast@latest`.
2. Drop the old module from your `go.mod` with `go mod tidy`.
