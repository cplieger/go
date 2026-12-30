// Package backupapi gives the backups of an app its calls: list them, make one,
// delete one, bring one back, and go back to what an update or a restore has
// replaced. No call hands out a file.
//
// The backups are those of [github.com/cplieger/go/sqlitestore/backup], and the
// calls are rows of an [httpwire.Table]. The hour, the folder and how many stay are
// a section of the app's settings ([Section]).
package backupapi
