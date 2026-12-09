# Upgrading

This page lists, newest first, what each breaking release of callgate changed and the edits an app makes for it. Do the edits of every release between your version and the new one, oldest first.

## Upgrading to v1.0.0-dev.9

`Gate.Bind` checks the credential against the stored disable records before it returns, so `State()` and `Config.Observer.State` report a stored disable from the start, before the credential's first call. It takes a context for that check. Make these edits in order:

1. Pass a context to every `Bind` call: `gate.Bind(credential)` becomes `gate.Bind(ctx, credential)`. Use the context of the code that binds, such as the app's start or the settings save, so a stopping app does not wait on the store. `Bind` still returns only the binding: a store it cannot read, or a context that ends first, is logged at ERROR, and the credential's calls check the records again.
2. Delete any refused-credential record the app keeps beside the gate, and derive the condition from `Gate.State()` alone. A condition the app stored so a disabled credential shows after a restart is no longer needed, since the gate's state now shows it.
