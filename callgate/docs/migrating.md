# Upgrading

This page lists, newest first, what each breaking release of callgate changed and the edits an app makes for it. Do the edits of every release between your version and the new one, oldest first.

## Upgrading to v1.0.0-dev.21

A malformed `Config.Destinations` entry no longer fails start: `ParseDestinations` drops it and names its position. The callwire module is now callgate's package `github.com/cplieger/go/callgate/callwire`, and callgate's go.mod requires httpwire v1.0.0-dev.51, which lists httpserver; a program that imports only callgate still links neither. Make these edits in order:

1. Build `Config.Destinations` with `callgate.ParseDestinations(entries)`, which returns the entries it keeps and the zero-based positions of those it dropped. Serve the positions as the setting's condition, and delete the handling of a Destinations error from `New`, `Set.Add` and `Reconfigure`, which no longer return one. A dropped entry's attempts answer `destination_refused`.
2. Drop `github.com/cplieger/go/callwire` from go.mod and import `github.com/cplieger/go/callgate/callwire`. An app on an httpwire older than v1.0.0-dev.51 moves to it, with httpwire's own upgrade steps.
3. Build the catalog without `callwire.CodeSpecs()`, and add `httpwire.AdapterUse{Adapter: callwire.Adapter()}` to each table whose rows call an upstream: the Adapter declares the same ten codes.
4. Add `callwire.Owner()` to the `Owners` of each such row, and delete the refusal codes and `outcome_unknown` from its `Codes`.
5. Replace `if w, ok := callwire.Refusal(res, time.Now()); ok { return w }; return res.Err` with `return res.Error()` after `Settle`, and in a read return `Call`'s error as it is, where you passed it to `Refusal` as `callgate.Result{Err: err}`. Code that compares `RefusedError.Code` keeps working, and `errors.Is(err, callgate.ErrHeld)` and the other sentinels now match too.

## Upgrading to v1.0.0-dev.9

`Gate.Bind` checks the credential against the stored disable records before it returns, so `State()` and `Config.Observer.State` report a stored disable from the start, before the credential's first call. It takes a context for that check. Make these edits in order:

1. Pass a context to every `Bind` call: `gate.Bind(credential)` becomes `gate.Bind(ctx, credential)`. Use the context of the code that binds, such as the app's start or the settings save, so a stopping app does not wait on the store. `Bind` still returns only the binding: a store it cannot read, or a context that ends first, is logged at ERROR, and the credential's calls check the records again.
2. Delete any refused-credential record the app keeps beside the gate, and derive the condition from `Gate.State()` alone. A condition the app stored so a disabled credential shows after a restart is no longer needed, since the gate's state now shows it.
