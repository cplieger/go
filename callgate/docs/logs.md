# Log lines

This page lists every line callgate writes, for whoever reads an app's log or builds an alert on it. A call writes none by itself: `Config.Observer` reports each call and each change of a gate's state, and your app decides what of it to log.

The message of a line is a name that never changes with the case. The field `detail` says what the line means for you, where the name does not say it. No line holds a credential or the text of an error.

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `callgate.credential.disabled` | Error | A credential was refused three times in a row and is not sent any more, once each time it goes off | `gate`, `status`, `detail` |
| `callgate.record.read_failed` | Error | The records of refused credentials cannot be read, so the call is refused and the next one reads them again | `gate`, `step` (`read` or `compare`), `err_class` |
| `callgate.record.write_failed` | Error | The record of a refused credential could not be written | `gate`, `err_class`, `detail` |
| `callgate.record.dropped` | Warn | More than 64 credentials are on record, and the oldest was dropped | `gate`, `age`, `detail` |
| `callgate.record.drop_failed` | Warn | The oldest could not be dropped | `gate`, `err_class`, `detail` |
| `callgate.attempt.undeclared` | Error | A call inside `Act` did not say whether it writes, and was not sent | `gate`, `method`, `detail` |
| `callgate.write.prune_failed` | Error | The write cap's old writes could not be removed from the store | `gate`, `err_class` |
| `callgate.cache.panicked` | Error | A fetch of `Cache` panicked after every caller had left | `key`, the type and the place of the panic |
| `callgate.check.panicked` | Error | A check of `Checker` panicked after every caller had left | `key`, the type and the place of the panic |
