# Log lines

This page lists every line filesafe writes, for whoever reads an app's log or builds an alert on it. filesafe returns its errors, so it logs only what a call cannot return. The lines go to the logger you pass with `WithLogger`, and to `slog.Default()` without one.

The message of a line is a name that never changes with the case. The field `detail` says what the line means for you, where the name does not say it. A path or a name stands in a line only when you handed in both the name and the logger.

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `filesafe.write.sync_failed` | Warn | A file was written, and its folder could not be flushed to the disk | `path`, `reason`, `detail` |
| `filesafe.folder.sync_failed` | Warn | A folder was made, and the one above it could not be flushed to the disk | `dir`, `reason`, `detail` |
| `filesafe.file.reachable` | Warn | Others can reach a file written under `WithMode` | `reach` |
| `filesafe.rename.sync_failed` | Debug | The rename failed, and so did the flush after it | `reason` |
| `filesafe.temp.close_failed` | Debug | An unfinished file could not be closed | `path`, `reason` |
| `filesafe.temp.remove_failed` | Debug | An unfinished file could not be removed | `path`, `reason` |
| `filesafe.probe.teardown_failed` | Debug | What `ProbeWritable` made could not be removed | `name`, `phase`, `reason` |
| `filesafe.cleanup.read_failed` | Debug | A sweep could not read a place, and goes on | `path`, `reason` |
| `filesafe.cleanup.open_failed` | Debug | A sweep could not open the folder of an old file | `path`, `reason` |
| `filesafe.cleanup.stat_failed` | Debug | A sweep could not look at an old file | `path`, `reason` |
| `filesafe.cleanup.remove_failed` | Debug | A sweep could not remove an old file | `path`, `reason` |
