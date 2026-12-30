# Upgrading

This page lists, newest first, each change of slogx that asks you to make an edit, and the edit. A section is named by its change, not by a release. To read the steps between the version you pin and the one you move to, run `git diff core/<old tag>..core/<new tag> -- core/slogx/docs/migrating.md` in a clone of cplieger/go; a change not listed asks nothing of you.

## A Format is written as a word

`slogx.Format` in JSON or in a log line is now `"text"` or `"json"`. It was the number 0 or 1.

1. If your app keeps a `Format` in a JSON file, write the word there. The number is refused.
2. If a query looks for the number in your log lines, look for the word.

## slogx builds for Linux only

slogx supports Linux only: CI now builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. Nothing changes on Linux.
