# Conditions

This page shows how your app tells people what is wrong with its store and its backups. It is for the developer of an app.

sqlitestore works out what is wrong and hands it to you as conditions of [`health`](../../health/docs/conditions.md). You put them beside the conditions of your app, for its status, its metrics and its log.

## Set it up

Add the codes of the store and of the backups to the list of your app:

```go
var Codes = slices.Concat(sqlitestore.ConditionCodes(), backup.ConditionCodes(), appCodes)
```

Then ask the store and the backups in the one function that says what is wrong with your app:

```go
wrong, unasked, err := set.Conditions(ctx)
if err != nil {
    logger.Debug("a part of the store could not be asked", "error", err)
}
all := slices.Concat(wrong, backups.State(time.Now()).Conditions)
all = known.Fill(all, unasked...) // known is one health.LastKnown for the app
conditionLog.Record(all)          // of health.NewConditionLog
```

`set.Conditions` looks at every file, also at one that did not open and so has no `DB`. Go on after its error: `wrong` has all that is known, such as saves that fail.

`unasked` has the codes of which nobody can tell now, such as the room on a disk that has gone. One of them was perhaps there before, so do not say that it is over. `health.LastKnown` keeps it, for your status page, your figures and the log alike. A code stands for all files, so beside a file that cannot be asked the condition of another one stays a while longer. After the store is closed, nobody can tell any of them.

`DB.State` has the same for one file, with its sizes and its saves.

You write the words for each code on your page. The library has none.

Some of them turn the health of your app red, because it cannot write where it has to, or its data is not where it was: `store_unreadable`, `store_lost`, `store_end_unknown`, `store_gone`, `store_saves_failing`, `backup_failed`, and `backup_folder_gone` once a backup could not be written there. They have `Unhealthy` set. After a failed backup by hand the last two end to be red as soon as the folder takes a small file, which the library tries every 15 minutes. Give the checks of your condition log to your `/healthz` for that, as [`health`](../../health/docs/conditions.md) shows.

## Those of a file

The `ID` is the name of the file, so two files of one app stay apart. The one that says most comes first.

| Code | Level | What it means | Facts |
| --- | --- | --- | --- |
| `store_unreadable` | problem | the file did not open, so nothing in it can be read or saved. The other files go on | `reason` |
| `store_lost` | problem | the data that was here is gone, and nobody has chosen yet between a backup and a fresh start | |
| `store_end_unknown` | problem | nobody knows how a save ended, and the file takes no more until it is opened anew | |
| `store_gone` | problem | the file or its log was deleted or replaced while it was open, or its disk is gone. No save is taken until it is back | |
| `store_damaged` | problem | the last check has found damage. Bring back a backup | |
| `store_saves_failing` | problem | for two minutes SQLite or the disk has refused every save. While `store_gone` stands it does not, and after that the two minutes begin anew. The store also writes a small file beside itself once an hour, so a full or read-only disk shows in an app that seldom saves | |
| `store_limit_reached` | problem | the file has reached its limit, or has a hundredth of it left | `in_use_bytes`, `max_bytes` |
| `store_limit_near` | warning | the file holds more than four fifths of its limit | `in_use_bytes`, `max_bytes` |
| `store_disk_low` | warning | the disk has less room than the file is large, or less than 256 MB. An update or a backup may not fit | `disk_free_bytes`, `needed_bytes` |
| `store_log_long` | warning | SQLite's log is longer than 64 MB, because a read stays open or the disk is slow | `log_bytes` |

When `Open` itself ends with an error, no `Set` is there to ask. An app that goes on all the same, to show what is wrong, makes the condition of each file with `sqlitestore.Unreadable(file, since, err)`.

The `reason` of `store_unreadable` decides what helps, so give each its own words:

| Reason | What helps |
| --- | --- |
| `damaged` | a backup |
| `missing` | the file, back in its place, or a backup |
| `log_alone` | the very file that was there, back in its place: its log is still there and can hold the newest saves. An older copy or a backup does not fit the log, so a person who has no more than that moves the log to another folder first, then takes a backup |
| `newer` | the newer version of your app, which wrote the file, or `store back`, which sets aside what was saved since the update |
| `copied` | `store confirm FILE` when the log of the file lies beside it, as after a person has moved or copied both here. Else a backup |
| `log_missing` | the very log that was there, back beside the file, when somebody still has it. An older one undoes newer saves, and nothing shows it. `store confirm FILE --without-log` when a person has opened the file with another SQLite program, which carries the log into it. Else a backup |
| `next_start` | a restart: the file could not be read for a moment and has missed the update |
| `no_access` | the right to read and write the file, its log and its folder, for the user that your app runs as. So it is after a person has copied them as root. Your app has changed nothing in it |
| `full` | room on the disk. The data is as it was, so no backup is needed |
| `read_only` | a folder that your app can write to: it is mounted read-only, or its disk has failed |
| `other` | the log of your app, which has the error |

`Since` is when the damage was found, also after a restart, and when the first save was refused. For a file that did not open it is the start of the app. For the others it is when `State` first saw them since the file was opened. So ask often enough, such as once a minute.

## Those of the backups

They have no `ID`. `last_good_at` is when the last good backup was made, of the file for which that is longest ago. It is missing when a file has none yet.

| Code | Level | What it means | Facts |
| --- | --- | --- | --- |
| `backup_folder_gone` | problem | the chosen folder was not there at the last try | `last_good_at` |
| `backup_failed` | problem | the last try has failed | `last_good_at` |
| `backup_late` | problem | a nightly backup is two hours late | `last_good_at` |
| `backup_old_stay` | warning | a backup that is too old could not be removed, so the folder grows | |

A backup that has failed is tried again after 15 minutes. So let an alert for `backup_failed` wait an hour, or a single failed try wakes somebody. `backup_late` tells a night without a backup.

## That of the settings

`Settings.Conditions` tells it, and `settings.ConditionCodes()` has its code. The `ID` is the name of the section.

| Code | Level | What it means | Facts |
| --- | --- | --- | --- |
| `settings_invalid` | problem | a stored value is not valid any more, such as after an update. What rests on it does not run, or goes by a safe value of your app, until a person has saved the section anew | `fields_count` |
