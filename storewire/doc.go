// Package storewire joins an app's [sqlitestore] files to its [httpwire] API.
//
// It keeps the answers of the calls that never run twice, in the save of what
// they do ([Part], [Keep], [Answers]), and gives each error of the store its
// answer ([Owner]).
package storewire
