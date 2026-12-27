# Commands for the server

This page shows how your app gets the command `store` with the package `storecmd`. It is for the developer of an app. A person uses the command on the server while the app is stopped, above all on the day it does not start.

```go
if len(os.Args) > 1 && os.Args[1] == "store" {
    os.Exit(storecmd.Run(ctx, backupConfig, os.Args[2:], os.Stdout, os.Stderr))
}
```

`backupConfig` is the `backup.Config` your app makes its [nightly backups](nightly-backups.md) with. Leave `Open` empty: the command opens the store itself.

It needs no shell in your image:

```sh
docker stop notes
docker run --rm -v notes:/data example/notes store check
```

| Command | What it does |
| --- | --- |
| `store check` | reads every file and says what is wrong. It changes no data and runs no update |
| `store backup` | makes a backup of every file |
| `store backups` | lists the backups, the newest first |
| `store restore NAME...` | takes backups back, one for each file, all of them or none |
| `store back` | returns to how the store was before the last update, restore or reset |
| `store confirm FILE` | takes a file that a person has moved here together with its log |
| `store reset FILE...` | puts new, empty files in the place of these. `store back` returns to the old ones |
| `store help` | lists the commands and the names of the files |

`store restore` asks for `--trusted` when others could have changed a backup, and for `--without-today` when what only today's file has would be lost.

The exit code is 0 when it is done, 1 when it could not be done or `check` has found something, and 2 when the command was not understood.
