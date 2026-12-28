// Package settingsapi gives the settings of an app its calls: read a section
// and save it under its tag, ask what a save would refuse, the history, a file
// to take away and a file to bring in.
//
// The values are those of [github.com/cplieger/go/sqlitestore/settings], and the
// calls are rows of an [httpwire.Table]. An app writes a [Section] for each group
// of settings, puts them into a [Set], and lists what [Adapter] returns in its
// table.
package settingsapi
