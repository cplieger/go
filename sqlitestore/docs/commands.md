# Commands for the server

This page shows how your app gets the command `store` with the package `storecmd`. It is for the developer of an app. A person uses the command on the server while the app is stopped, above all on the day it does not start.

```go
if len(os.Args) > 1 && os.Args[1] == "store" {
    os.Exit(storecmd.Run(ctx, backupConfig, os.Args[2:], os.Stdout, os.Stderr))
}
```

`backupConfig` is the `backup.Config` your app makes its [nightly backups](nightly-backups.md) with. Leave `Open` empty: the command opens the store itself.

It needs no shell in your image. With `docker compose run` it has the folders and the user of your app:

```sh
docker compose stop notes
docker compose run --rm notes store check
```

As another user the command changes nothing and says so. Files it made could not be opened by your app.

| Command | What it does |
| --- | --- |
| `store check` | reads every file and says what is wrong. It runs no update |
| `store backup` | makes a backup of every file |
| `store backups` | lists the backups, and what was replaced and can come back |
| `store restore NAME...` | takes backups back, one for each file, all of them or none |
| `store back [NAME]` | returns to how the store was before the last update, restore or reset, or to an older state from the list |
| `store confirm FILE` | takes a file that a person has moved here together with its log |
| `store reset FILE...` | puts new, empty files in the place of these |
| `store help` | lists the commands and the names of the files |

What `restore`, `back` and `reset` replace stays for 30 days, and `store back` returns to it.

| Option | When a person needs it |
| --- | --- |
| `--trusted` | others could have changed a backup, by the rights of the file or its folder |
| `--without-today` | what only today's file has would be lost, because this version cannot read it |
| `--from=FOLDER` | the backups are in another folder. It works for `backups` and `restore` |
| `--without-log` | a person has opened the file with another SQLite program, which carries the log into it. It works for `confirm` |

The exit code is 0 when it is done, 1 when it could not be done or `check` has found something, and 2 when the command was not understood.
