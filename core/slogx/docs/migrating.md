# Upgrading

This page lists, newest first, each change of slogx that asks you to make an edit, and the edit. A section is named by its change, not by a release. To read the steps between the version you pin and the one you move to, run `git diff core/<old tag>..core/<new tag> -- core/slogx/docs/migrating.md` in a clone of cplieger/go; a change not listed asks nothing of you.

## JSON is the form of a log unless somebody asks for text

`Options{}` builds a JSON handler, where it built a text one, and `ParseFormat` has no second argument any more: a form that nobody set, or that it does not know, is `JSON`.

1. Delete the second argument of each `ParseFormat` call. If your app gave `slogx.Text` there, its log changes to JSON for everybody who has not set the form, or has set one that `ParseFormat` does not know. If your warning about such a value names the form it falls back to, let it say `json`. Say so in the release notes, with the line that brings text back, such as `LOG_FORMAT=text`.
2. If an alert, a dashboard or a log query reads your app's lines as text, let it read JSON before that version runs there.
3. If your app or a test of it relies on text without saying so, write `Format: slogx.Text`.
4. The numbers behind the two names have changed places. A `Format` that something stored as a number, such as `encoding/gob`, reads as the other one: store the word that `MarshalText` gives. In a JSON file it is a word already.
5. A `time.Duration` that you hand to a log call as an attribute is `"1m0s"` in JSON now, as in text. It was the number of nanoseconds. Inside a list or a struct it still is. If something reads that number, log a number of your own, such as `"duration_ms", d.Milliseconds()`.

## A Format is written as a word

`slogx.Format` in JSON or in a log line is now `"text"` or `"json"`. It was the number 0 or 1.

1. If your app keeps a `Format` in a JSON file, write the word there. The number is refused.
2. If a query looks for the number in your log lines, look for the word.

## slogx builds for Linux only

slogx supports Linux only: CI now builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. Nothing changes on Linux.
