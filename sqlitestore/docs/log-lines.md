# Log lines

This page lists every line that sqlitestore writes to the log of your app. It is for whoever writes the page on monitoring for an app, or a rule over its log. The lines go to `Config.Logger`, or to the default logger of `slog` when there is none.

The message is a fixed name, and everything else is a field. No field holds a value from your tables. `file` is the name of a file in your `Config`. `who` is the name that your app gave for a person. `error` is the text of the error.

Most of what is wrong is a [condition](conditions.md) too. That is the better base for an alert, because it stays while it holds.

## The store

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `sqlitestore.save.unknown` | ERROR | nobody knows how a save ended. The file takes no more saves and reads until it is opened anew | `file`, `error` |
| `sqlitestore.file.not_in_place` | ERROR | the file or its log was deleted or replaced while it was open, or its disk is gone. No save is taken | `file` |
| `sqlitestore.file.back` | INFO | the same file is in its place again, and saves go on | `file` |
| `sqlitestore.damage.found` | ERROR | a check has found damage. Bring back a backup | `file`, `since`, `problems` |
| `sqlitestore.damage.gone` | INFO | a later check has found nothing | `file` |
| `sqlitestore.damage.not_noted` | WARN | the damage is not known any more after a restart, until the next check | `file`, `error` |
| `sqlitestore.damage.note_stays` | WARN | the damage is gone, and after a restart it is told again until the next check | `file`, `error` |
| `sqlitestore.save.long` | WARN | a save has taken longer than a second | `file`, `seconds` |
| `sqlitestore.read.end_failed` | WARN | a read has not ended cleanly. What it has read is right | `file`, `error` |
| `sqlitestore.file.unreadable` | WARN | a file could not be read before a change, such as a restore | `file`, `error` |
| `sqlitestore.listener.panic` | ERROR | a function for `DB.OnSaved` has ended in a panic. The save is stored | those of `slogx.PanicAttrs` |

## The folder

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `sqlitestore.folder.reach_wide` | WARN | others can read the folder of the live files | `reach` |
| `sqlitestore.folder.link_not_safe` | WARN | somebody else could change a link on the way to the folder | `error` |
| `sqlitestore.folder.not_clean_yet` | WARN | something old could not be removed. The next start tries again | `error` |
| `sqlitestore.lock.close_failed` | WARN | the lock could not be closed. The system takes it back when the app ends | `error` |
| `sqlitestore.clock.not_kept` | WARN | the time of the last write could not be kept | `error` |

## Updates and restores

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `sqlitestore.update.start` | INFO | your app has new steps, and files go through them | `version`, `files` |
| `sqlitestore.update.done` | INFO | all of them have | `version` |
| `sqlitestore.update.file_left_out` | WARN | one file could not, because it is damaged. The others have | `file`, `error` |
| `sqlitestore.step.panic` | ERROR | a function of a step or a part has ended in a panic. Nothing has changed | those of `slogx.PanicAttrs` |
| `sqlitestore.log.set_aside` | WARN | a log lay beside a file that was closed in order, such as an older copy in the place of a lost one. It is kept in that folder for 30 days | `file`, `in`, `bytes` |
| `sqlitestore.before.removed_for_room` | WARN | the disk was too full for a change, so an older state that was set aside is gone | `name` |
| `sqlitestore.change.mark_left` | WARN | a change is done, and the next start clears up after it | `error` |
| `sqlitestore.numbers.unknown` | WARN | the file of today could not be read, so a number of a row can be given a second time | `error` |

## The backups

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `backup.made` | INFO | a backup is there and was checked | `name`, `why`, `bytes`, `seconds` |
| `backup.failed` | ERROR | none was made. A nightly one is tried again after 15 minutes | `file`, `error` |
| `backup.ended_by_close` | WARN | your app has closed its store in the middle. The next run makes it | `file`, `error` |
| `backup.removed` | INFO | an old one is gone, because a newer one took its place | `name` |
| `backup.remove_failed` | ERROR | an old one could not be removed, so the folder grows | `name`, `error` |
| `backup.folder.unreadable` | WARN | the folder of the backups could not be read | `error` |
| `backup.folder.reach_wide` | WARN | others can read the folder of the backups | `reach` |
| `backup.keep_all.not_noted` | WARN | that no backup is to be removed could not be written down. This start knows it all the same | `error` |
| `backup.keep_all.unreadable` | WARN | what an earlier start has written down about that cannot be read, so all backups stay for a day | `error` |
| `backup.room_given_back` | INFO | a file was written anew, and the disk has the room of deleted rows again | `file`, `bytes`, `seconds` |
| `backup.room_not_given_back` | WARN | that has failed. The next night tries again | `file`, `error` |
| `backup.live_file_not_checked` | WARN | the nightly check could not be made. It is tried again after 15 minutes | `file`, `error` |
| `backup.optimize_failed` | WARN | SQLite could not look at how the rows are spread, so a query may be slower | `file`, `error` |
| `backup.brought_back` | INFO | a restore or a way back that a person asked for is done | `names`, `back`, `who` |
| `backup.not_brought_back` | WARN | it was refused, and nothing has changed | `names`, `back`, `who`, `refused`, `error` |
| `backup.withdrawn` | INFO | a person has taken it back before the restart | `names`, `back`, `who` |
| `backup.outcome_not_kept` | WARN | how it went could not be written down. The store itself shows whether it was done | `error` |
