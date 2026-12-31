# Upgrading

This page lists, newest first, each change of storewire that asks you to edit your code, and the edits. To find the steps between your version and the new one, run `git diff storewire/<your version>..storewire/<new version> -- storewire/docs/migrating.md` in a clone of cplieger/go, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

## The document lists what can wait for you

The answer of `needs.list` has your own type for its codes, so the API document names each of them. On the wire nothing changes.

1. Take the type that your `status.get` has for its codes, or write one with `Values`, `Open` and `Bytes` as [What waits for you](needs.md#set-it-up) shows it. If your list has more than conditions in it, let `Values` list those codes too.
2. Write `needs.Adapter[Code]()` in place of `needs.Adapter()`.
3. If you serve `needs.list` yourself, embed `needsapi.Need[Code]` and call `needs.Judge[Code]`.
4. A `needsapi.Marked` or `needsapi.Which` has a plain `needsapi.Code`, as before.
5. In a client that wiregen writes, the types are `List_Code` and `Row_Code` now, after your own type. `TSNames` gives them other names.

## A check says what a save deletes

Where a section has `Removes`, the check of its save warns with `save_deletes` at each field that would delete something.

1. Give that code its words in your page.
2. If a `Rule` of yours warns of the same deletion, take that out, or the page says it twice.
3. If a set with `Removes` has no `May`, and reading takes another right than saving, give it one.

## What waits for you remembers when it first saw a condition

`needsapi.Config.Conditions` returns three values. The second one has the codes of which nobody can tell now, such as those of a disk that does not answer.

1. Return `nil` as the second value of your function, or the codes that could not be asked. For a file of `sqlitestore` they are `State.Unasked`.
2. If you serve `needs.list` yourself, take the conditions from `needs.Conditions(ctx)` in place of your own function, so that a mute fits them after a restart. Let `status.get` take them from there too.
3. If you kept the beginning of a condition over a restart for the mutes, you can take that out.

## A settings file of an older version comes in

`settings.import` takes a file that an older version of your app has written. Three cases that were `settings_file_foreign` have a code of their own now: `settings_file_newer`, `settings_file_too_old` and `settings_file_breaks_rule`.

1. If your page or your program looks for `settings_file_foreign`, give the three new codes words of their own. [A file of settings](settings.md#a-file-of-settings) says what a person does in each case.
2. If a table has `Give`, let its `Take` read what your version before has given.

## A save that deletes names its fields

`Section.Removes` answers the names of the fields that delete something, in place of a yes or no. A refusal stands at these fields. A file of settings is asked by the same rule now, so a section with a `RemoveAction` need not be `Local` any more.

1. If you have a `Removes`, answer the fields as they are named in JSON: `[]string{"days"}`.
2. If a key with the right may delete as well, and a person only after a recent sign-in, set `RemoveByKey`.

## The settings are at one address in every app

`Set.Name` is `settings`, also when you leave it out, or `signin` for the set of the sign-in. `Adapter` refuses any other.

1. Leave the name of your app's own set out, or write `settings`. Its calls are at `/settings/`.
2. If the settings of the sign-in are a set of their own, name it `signin`. Its calls are at `/signin/`.
3. Where an address has changed, change your page and your programs.

## The time zone comes with the library

`settingsapi.General` is a section `general` with the field `time_zone`, and `settingsapi.TimeZone` the type for a section of your own. If you have written one by hand, you can use this one. The names stay as they are, and a wrong name is refused with `malformed`.

## An entry can wait for one person alone

`needsapi.Entry` has the new field `Person`. An app with one person has nothing to do.

1. If an entry is for one person alone, name them there. Nobody else can mute it then. Where several people are asked for the same, give each an entry with an `ID` of its own.
2. Give `Judge` only the entries that the caller may see, those with another `Person` left out, and count only these.
3. When an entry of one person begins or ends, call `Changed` with that person, so nobody else's page hears of it.
4. `needsapi.Rename`, which was in v1.0.0-dev.19 alone, is gone. A mute belongs to the `ID`, so give an entry one that does not change.

## A table says what its rows look like in a settings file

`settingsapi.Table` has the new field `Give`. Without it a table goes out as before, so there is nothing to do for it. With it, a file from before still has the table's own columns: let `Take` take both, or refuse a row without the fields it needs. `Importer.Import` gives its function a map of the tables in place of their names, as `Settings.Export` of sqlitestore takes them.

1. If you call `Importer.Import` yourself, change the function you give it: its last argument is `tables map[string]settings.GiveRows`, and you pass it on as it is.

## The nightly backup is made in the app's time zone

`backupapi.Calls` has `Night` in place of `Hour`. It gives the hour and its time zone, as `Backups.Nights` of sqlitestore takes them.

1. Start the nights with `go backups.Nights(ctx, calls.Night)`.
2. Set `Zone` in the `backupapi.Config` to a function that gives your setting `general.time_zone` as a `*time.Location`. Without it the hour stays one of the container's clock.
3. Show `time_zone` of the state beside the hour.

## Who may choose the folder for the backups

`backupapi.Config` has the new field `Settings`, and `backupapi.New` refuses a `Config` without it. An API key with the right for your settings can set the backups up now, but for keeping fewer of them ([Who may do what](backups.md#who-may-do-what)).

1. Set `Settings` to the access that is the `Save` of your `settingsapi.Set`.
2. Let the `Person` of your guard ask for a full sign-in of a moment ago for the action `keep_fewer_backups`.
3. Give the right for the settings to everybody who has the one of `Restore`. The calls for the folder ask for it now, and so does saving the section `backups`.
