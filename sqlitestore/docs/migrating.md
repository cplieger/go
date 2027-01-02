# Upgrading

This page lists, newest first, each change of sqlitestore that asks you to edit your code, and the edits. To find the steps between your version and the new one, run `git diff sqlitestore/<your version>..sqlitestore/<new version> -- sqlitestore/docs/migrating.md` in a clone of cplieger/go, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

## The store reports a file that did not open

`Set.Conditions` says what is wrong with the whole store. A file that did not open has the new condition `store_unreadable`, with the reason. It had none before, because it has no `DB`, so each app had a code of its own.

1. Call `set.Conditions(ctx)` in place of the loop over your files with `DB.State`. Go on after its error. Keep `DB.State` where you show the size of a file.
2. Keep the line in your log for the error of `Set.DB` at the start. It says more than the reason.
3. Take out your own code for a file that did not open, and look for its name in your alert rules, tests and pages.
4. Give the code `store_unreadable` its words in your page, for each `reason`. See [Conditions](conditions.md#those-of-a-file).

## Backups on any mount are signs of a lost store

An app whose data was gone took itself for a new one when its backups lay in a folder that is mounted below `/backups`.

1. If a person can choose such a folder in your app, name `/backups/*/notes-*.db` in `Config.Signs`, with the name of your app.
2. If your app looks through these folders itself, take that out. `sqlitestore.Left(ctx, config)` names what is there.

## A store that was begun anew after a loss remembers it

After `CreateAnew` beside a backup or a key of a lost store, `Set.Lost` is true at every start until a person has chosen, and each file has the new condition `store_lost`. No backup is made meanwhile, and `Backups.Run` by hand returns `ErrLost`.

1. When the person chooses to begin with nothing, call `Set.StartFresh`. A restore needs no call.
2. Show your first setup for as long as `Set.Lost` says so, and not only after `ErrLost`.
3. Give the code `store_lost` its words in your page.

## A state that cannot be read whole is no error

`DB.State` returned an error when the disk below the store was gone, and the conditions beside it. An app that ended its look at that error lost just what it needed on that day. The reason is in `State.Why` now, and the error means that the store is closed or the context has ended.

1. If you log that error, log `State.Why`.
2. If your app takes the conditions in spite of an error, end at the error now.
3. If your app shows the sizes of `State`, show none while `State.Why` is set. One that could not be read is 0, and "0 bytes free" would send a person to the wrong place.

## A key file from before a later key

`Set.CheckKey` took the key file from before for the right one, also when the store had got a new key since. `Key.Newer` tells it now. See [The key of your app](key.md#look-at-the-start).

1. Ask for `k.Newer` right after `k.Foreign`, and treat it the same way: say which key file is missing, and save no new secret.
2. Where a person goes on with the old key all the same, call `set.NewKey` with it.

## The store counts what is sealed

`settings.Sealed` is gone. `Set.CheckKey` counts in all files and parts, and says as well when the key file is that of another installation. See [The key of your app](key.md).

1. Name each column that your key has sealed in `Part.Sealed`.
2. Call `set.CheckKey(ctx, sealer)` after `Open`, outside of a save, in place of `settings.Sealed`. You need no names of columns and no numbers of other libraries there.
3. Where a person gives the old key up, call `set.NewKey` with the sealer of the new one.
4. Where your app makes the key of a first start, call `set.NewKey` right after it. Else the file of another installation that somebody puts there before the next start is not told apart.

## Settings that are not valid give no value

`Section.Get` returns the value alone, and `settings.ErrInvalid` in place of one that your version does not take or cannot read. `Section.Stored` returns what `Get` returned before.

1. Give `settings.New` the check of your types as its third argument, `httpwire.FieldsRefused`, or `nil` without httpwire. A default that this check refuses ends the start.
2. Where your app acts by a setting, call `Get` with the names of the fields that this place rests on, and stop that one thing with `ErrInvalid`. The compiler finds each place, since `st.Value` no longer builds after `Get`.
3. Where a page shows the section, call `Stored` in place of `Get`.
4. Add `settings.ConditionCodes()` to the codes of your app, and `Settings.Conditions` to its conditions.

## A file that goes away while it is open

A save into a file that somebody has deleted or replaced said that all was well, and at the next start the data was gone. It returns the new error `ErrGone` now, and the condition `store_gone` tells your people. See [Files and errors](files.md#when-the-folder-goes-away-while-your-app-runs).

1. Give the code `store_gone` its words in your page.
2. If your app does something by itself after a save that failed, look whether that is right for `ErrGone` too.

## A store that is gone is no first start

`Create` returns the new error `ErrLost` when there is no store, and a backup or a key beside its place says that there was one.

1. Name the file with your app's key in `Config.Signs`, and your folder for the backups if it is not `backups` beside the live one. Where other apps can have their backups in the same folder, name yours alone: `/backups/notes-*.db`.
2. End the start with `ErrLost`, and log `storecmd.Explain`.
3. If your setup shows the backups to whoever sets your app up, call `CreateAnew` in place of `Create`.
4. `Open` returns `ErrNotMounted` in place of `ErrMissing` when nobody has mounted the data folder. If you call `Create` after `ErrMissing` alone and end the start with every other error, there is nothing to do.
5. If a version before kept its data in another database, its key is there at the first start with this one, and nothing is lost. So look for the old file, and call `CreateAnew` and then `Set.StartFresh` when it is there. Its old copies count for nothing in any case.

## Conditions come as those of health

`State.Conditions` of a file is a field in place of a method, and it has a `health.Condition` for each with its level, its beginning and its facts. `State.Conditions` of the backups has the same. The codes are the ones from before, so your alert rules and your words for them stay. See [Conditions](conditions.md).

1. Put `sqlitestore.ConditionCodes()` and `backup.ConditionCodes()` into the list of your app's codes. They take the place of the functions `Conditions()` of both packages.
2. Take `State.Conditions` as it is where you made a condition of each code yourself. Where you need the code alone, it is the field `Code`.
3. Do not say that a condition is over when its code is in `State.Unasked`.
4. The name of a `File` stands in its conditions, so it has lower case letters, digits, `-` and `_` alone. With another one the store does not open. If yours is another, rename the file and its log while your app is stopped.
