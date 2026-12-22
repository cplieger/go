# Upgrading

This page lists, newest first, each change of errcode that asks you to make an edit, and the edit. A section is named by its change, not by a release. To read the steps between the version you pin and the one you move to, run `git diff errcode/<old tag>..errcode/<new tag> -- errcode/docs/migrating.md` in a clone of cplieger/go; a change not listed asks nothing of you.

## errcode builds for Linux only

errcode supports Linux only: CI no longer builds or tests it on Windows or macOS. Build and deploy it for Linux; a program that must build for another system keeps its current pin. Nothing changes on Linux.
