// Package testhook lets storetest stand in for the disk at the moments of a save
// and a read that a test cannot reach from outside.
package testhook

import "sync"

// Hooks are called at their moment when a test has set them. A nil one is not.
type Hooks struct {
	// Before runs right before the commit. Its error refuses the save: nothing
	// is stored.
	Before func() error
	// Commit runs in place of the commit, which it is given. An error that is
	// not SQLite's means that nobody knows how the save ended.
	Commit func(commit func() error) error
	// Read runs before a read begins. Its error is the read's.
	Read func() error
}

var hooks sync.Map // the *sqlitestore.DB to its Hooks

// Set puts h at db, and returns what takes it away again.
func Set(db any, h Hooks) (undo func()) {
	hooks.Store(db, h)
	return func() { hooks.Delete(db) }
}

// For returns the hooks at db, none where no test has set any.
func For(db any) Hooks {
	h, _ := hooks.Load(db)
	set, _ := h.(Hooks)
	return set
}
