# Upgrading

This page lists, newest first, what each breaking release of webbundle asks you to change. Do the edits of every release between your version and the new one, oldest first.

## Upgrading to v1.0.0-dev.27

webbundle now builds on `github.com/cplieger/go/httpserver/v3`, and its page table is a type of its own. `Config.Pages`, `RenderPages` and `RenderPageCorpus` take `[]webbundle.Page` instead of `[]httpserver.Page`. `webbundle.Page` has the same `Name`, `Pattern` and `Shell` fields, so one edit covers it:

1. In your bundle program, convert the UI package's `[]httpserver.Page` before you pass it to webbundle, each page with `webbundle.Page(p)`, as the README's usage example does in `webPages`. A literal page table written for webbundle alone changes `httpserver.Page{...}` to `webbundle.Page{...}`.

Your app's own `httpserver.SPA` call keeps its `[]httpserver.Page` and may stay on `httpserver/v2`; webbundle no longer ties it to a major. To move it to `httpserver/v3`, follow that module's [upgrading steps](../../httpserver/docs/migrating.md#upgrading-to-v300-dev1).
