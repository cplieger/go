// Package testhook lets storetest stand in for the disk at the moments of a save
// and a read that a test cannot reach from outside.
package testhook

import (
	"slices"
	"sync"
	"sync/atomic"
)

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

// FreeRoom stands in for what a disk says is free, for the tests of a full one.
var FreeRoom atomic.Pointer[func() int64]

// SmallFile stands in for the small file that shows whether a disk takes anything.
var SmallFile atomic.Pointer[func() error]

// ReadOnly says that every file system can only be read.
var ReadOnly atomic.Bool

// Mounts stands in for the mounts of a container, for the tests of a folder nobody has
// mounted.
var Mounts atomic.Pointer[string]

var (
	mu    sync.RWMutex
	hooks = map[any][]*Hooks{} // by the *sqlitestore.DB
)

// Set adds h at db, where it stands before what was set earlier, and returns
// what takes h alone away again.
func Set(db any, h Hooks) (undo func()) {
	mu.Lock()
	defer mu.Unlock()
	hooks[db] = append(hooks[db], &h)
	return func() {
		mu.Lock()
		defer mu.Unlock()
		if hooks[db] = slices.DeleteFunc(hooks[db], func(o *Hooks) bool { return o == &h }); len(hooks[db]) == 0 {
			delete(hooks, db)
		}
	}
}

// For returns the hooks at db, of each kind the one set last.
func For(db any) (all Hooks) {
	mu.RLock()
	defer mu.RUnlock()
	for _, h := range hooks[db] {
		if h.Before != nil {
			all.Before = h.Before
		}
		if h.Commit != nil {
			all.Commit = h.Commit
		}
		if h.Read != nil {
			all.Read = h.Read
		}
	}
	return all
}
