# Upgrading

This page lists, newest first, the steps each change to textsafe asks of you. To see the steps between two pins, run `git diff textsafe/<old>..textsafe/<new> -- textsafe/docs/migrating.md` in a clone of cplieger/go. A change not listed asks nothing of you, and no release up to v1.1.1 asked for an edit.

## Version 2: secrets are the last argument of every function

`RedactSingleLineCapped` is gone. Every function that gives back text takes the secrets as its last arguments instead, and finds them also as JSON or a URL writes them ([Taking a known secret out of a text](secrets.md)).

1. Import `github.com/cplieger/go/textsafe/v2`.
2. Replace `RedactSingleLineCapped` by `SanitizeSingleLineCapped`. The arguments stay as they are. Leave out a secret you passed a second time in an escaped form.
3. `SanitizeSingleLineBounded(s, n)` returns at most `n` bytes, with its `...` among them. It returned up to three more. Change a test that compares the whole text, and add three to `n` where the length matters to you.
4. Convert a marker that is a `string` variable: `textsafe.Marker(m)`. A constant needs no change. The marker has a type of its own so that a secret cannot take its place.
5. Put a function around one that you hand on as a value: `func(s string) string { return textsafe.Sanitize(s) }`.

## textsafe builds for Linux only

textsafe supports Linux only: CI now builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. Nothing changes on Linux.

## BearerCredential and IsToken68 added

This change adds two functions and changes nothing that exists, so no edit is needed. `BearerCredential(h map[string][]string) (string, bool)` reads the one bearer credential a request header presents and takes `r.Header` as it is. `IsToken68(s string) bool` checks a configured token against the alphabet that reader accepts. A server that reads `Authorization` itself can delete its reader and call `BearerCredential`; [Reading a bearer credential](bearer.md) gives the grammar.
