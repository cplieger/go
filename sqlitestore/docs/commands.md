# Commands for the server

This page shows how your app gets the command `store` with the package `storecmd`. It is for the developer of an app. A person uses the command on the server while the app is stopped, above all on the day it does not start.

```go
if len(os.Args) > 1 && os.Args[1] == "store" {
    os.Exit(storecmd.Run(ctx, backupConfig, os.Args[2:], os.Stdout, os.Stderr))
}
```

`backupConfig` is the `backup.Config` your app makes its [nightly backups](nightly-backups.md) with. Leave `Open` empty: the command opens the store itself. If your program on the server has another name than your app, put it into `Program`, so that the command names the right one in what it says. In an image without a shell that is the whole line before `store`, such as `docker compose run --rm notes`. A sentence about your app, such as "Stop notes", has its name from `App`.

Make the `sqlitestore.Config` in one function, for your server and for the command. A part that only the server names makes every backup look like one of a newer version, and nobody can take it back. `settings.New` needs a sealer where a section has secrets. For the command `sealed.NewEphemeral()` is enough, since it opens no secret. Leave `KeyID` empty then, or its backups have the name of a key that nobody has.

If your app has a key file, give the command a `KeyGone` of its own in `backupConfig`, which looks for that file:

```go
backupConfig.KeyGone = func() bool {
    _, err := sealed.OpenKeyFileReadOnly(ctx, keyFile)
    return err != nil
}
```

It also says so of a file that is damaged or that the command may not read, for a stop loses the key then too.

When the file goes [while your app runs](key.md#when-the-key-file-goes-while-your-app-runs), your app alone still has the key, and a stop loses it. Each command that finds your app running then says to put the file back first. Without `KeyGone` it says to stop your app.

It needs no shell in your image. With `docker compose run` it has the folders and the user of your app. Look first whether the key file is in its place, if your app has one. Then stop your app:

```sh
docker compose stop notes
docker compose run --rm notes store check
```

As another user the command changes nothing and says so. Files it made could not be opened by your app.

| Command | What it does |
| --- | --- |
| `store check` | reads every file and says what is wrong. It runs no update |
| `store backup` | makes a backup of every file, and removes none |
| `store backups` | lists the backups, and what was replaced and can come back. When the folder of your app has none, it lists those in the other folders that `Config.Signs` names |
| `store restore NAME...` | takes backups back, one for each file, all of them or none |
| `store back [NAME]` | returns to how the store was before the last update, restore or reset, or to an older state from the list |
| `store confirm FILE` | takes a file that a person has moved here together with its log |
| `store reset FILE...` | puts new, empty files in the place of these, and takes back a restore that waits for the next start |
| `store help` | lists the commands and the names of the files |

What `restore`, `back` and `reset` replace stays for 30 days, and `store back` returns to it. Your app reads in `Backups.Last` that a `restore` or `back` was done.

Give your settings as `Settings` in the `backup.Config`, by the name of the file that has them. An app whose sign-in keeps its settings in another file gives both: `{"notes": all, "accounts": signIn}`. Then `restore` and `back` end with the settings that count from the next start on, one line for each section. So whoever brings back a backup from before they had switched something off sees it before the start. Of a secret the line has only whether it is there.

| Option | When a person needs it |
| --- | --- |
| `--without-today=FILE` | this version cannot read today's file. With `restore`, what only that has is lost. With `back`, what was removed since is there again |
| `--from=FOLDER` | the backups are in another folder, as `store backups` says it. It works for `backups` and `restore` |
| `--without-log` | a person has opened the file with another SQLite program, which carries the log into it. It works for `confirm` |

`store backup` removes no older backup, because it does not know how many your app keeps by its settings. Your app removes those beyond that number in the next night.

`store restore` takes only files that your app has made with `backup`. A copy of a live file is refused, also when it was made while the app was stopped.

When your app cannot open its store, let it log what a person can do. `storecmd.Explain("notes", err)` turns the error of `Open` or `Set.DB` into one or two sentences that name the command.

The exit code is 0 when it is done, 1 when it could not be done or `check` has found something, and 2 when the command was not understood.
