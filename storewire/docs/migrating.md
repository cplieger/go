# Upgrading

This page lists, newest first, each change of storewire that asks you to edit your code, and the edits. To find the steps between your version and the new one, run `git diff storewire/<your version>..storewire/<new version> -- storewire/docs/migrating.md` in a clone of cplieger/go, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

## A settings file of an older version comes in

`settings.import` takes a file that an older version of your app has written. Three cases that were `settings_file_foreign` have a code of their own now: `settings_file_newer`, `settings_file_too_old` and `settings_file_breaks_rule`.

1. If your page or your program looks for `settings_file_foreign`, give the three new codes words of their own. [A file of settings](settings.md#a-file-of-settings) says what a person does in each case.
2. If a table has `Give`, let its `Take` read what your version before has given.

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
