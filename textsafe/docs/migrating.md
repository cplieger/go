# Upgrading

This page lists, newest first, the steps each change to textsafe asks of you. To see the steps between two pins, run `git diff textsafe/<old>..textsafe/<new> -- textsafe/docs/migrating.md` in a clone of cplieger/go. A change not listed asks nothing of you, and no release up to v1.1.1 asked for an edit.

## textsafe builds for Linux only

textsafe supports Linux only: CI no longer builds or tests it on Windows or macOS. Build and deploy it for Linux; a program that must build for another system keeps its current pin. Nothing changes on Linux.

## BearerCredential and IsToken68 added

This change adds two functions and changes nothing that exists, so no edit is needed. `BearerCredential(h map[string][]string) (string, bool)` reads the one bearer credential a request header presents and takes `r.Header` as it is. `IsToken68(s string) bool` checks a configured token against the alphabet that reader accepts. A server that reads `Authorization` itself can delete its reader and call `BearerCredential`; [Reading a bearer credential](bearer.md) gives the grammar.
