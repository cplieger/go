# Log lines

This page lists every line filesafe writes, for whoever reads an app's log or builds an alert on it. filesafe returns its errors, so it logs only what a call cannot return. The lines go to the logger you pass with `WithLogger`, and to `slog.Default()` without one.

The message of a line is a name that never changes with the case. The field `detail` says what the line means for you, where the name does not say it. A line about a file you named has that name only when you handed in a logger too. A line about an unfinished file of filesafe's own, or about a file that a sweep looks at, always has its path.

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `filesafe.write.sync_failed` | Warn | A file was written, and its folder could not be flushed to the disk | `path`, `reason`, `detail` |
| `filesafe.folder.sync_failed` | Warn | A folder was made, and the one above it could not be flushed to the disk | `dir`, `reason`, `detail` |
| `filesafe.file.reachable` | Warn | Others can reach a file that `WithMode` was to keep private, or filesafe cannot show that they cannot. It comes from a write, a pending file and `ProbeWritable` | `reach` |
| `filesafe.rename.sync_failed` | Debug | The rename failed, and so did the flush after it | `reason` |
| `filesafe.temp.close_failed` | Debug | An unfinished file could not be closed | `path`, `reason` |
| `filesafe.temp.remove_failed` | Debug | An unfinished file could not be removed | `path`, `reason` |
| `filesafe.probe.teardown_failed` | Debug | `ProbeWritable` had failed already, and its own file could not be closed or removed either | `name`, `phase`, `reason` |
| `filesafe.cleanup.read_failed` | Debug | A sweep could not read a place, and goes on | `path`, `reason` |
| `filesafe.cleanup.open_failed` | Debug | A sweep could not open the folder of a file with a name like filesafe's own | `path`, `reason` |
| `filesafe.cleanup.stat_failed` | Debug | A sweep could not look at such a file, which can have gone meanwhile | `path`, `reason` |
| `filesafe.cleanup.remove_failed` | Debug | A sweep could not remove such a file, which was old enough | `path`, `reason` |
