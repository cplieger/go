// Package sqlitestore keeps an app's data in SQLite files that survive power
// cuts, failed disks and updates.
//
// The app writes its own SQL. The package opens the files of one folder under
// one lock ([Open], [Create]), changes their tables by numbered steps, and runs
// saves and reads ([DB.Save], [DB.Read]). When Save returns nil, the save is on
// the disk. An update changes every file or none, and [Back] returns to the
// state before it.
//
// SQLite and its driver, modernc.org/sqlite, are pure Go here: no C compiler is
// needed. Only Linux is supported.
package sqlitestore
