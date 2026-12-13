# Upgrading

This page lists, newest first, what each breaking release of toast changed and the edits an app makes for it. Do the edits of every release between your version and the new one, oldest first.

## Moving from github.com/cplieger/toast

toast is back in the `cplieger/go` repository at `github.com/cplieger/go/toast`. `github.com/cplieger/toast` v1.0.0-dev.1 to v1.0.0-dev.5 held the same code under that other path, and it gets no further releases.

1. Replace the import path `github.com/cplieger/toast` with `github.com/cplieger/go/toast` in every import, `toast/toasttest` included, and run `go get github.com/cplieger/go/toast@latest`.
2. Drop the old module from your `go.mod` with `go mod tidy`.
