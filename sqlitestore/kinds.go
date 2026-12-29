package sqlitestore

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"slices"
	"sync"

	"github.com/cplieger/go/core/slogx"
)

// Change is what a save has said it changed.
type Change struct {
	// Epoch is new at every opening. Numbers of two epochs do not compare.
	Epoch string
	// Kind is a kind of data, "films". That of a library begins with its name
	// and a dot, "toast.sends".
	Kind string
	// Number has grown with this save, and with every one before it that changed
	// the kind.
	Number uint64
	// Keys are the ones Changed was given, such as one chat of thousands. They
	// are not stored. Not everybody who may see the kind may see each of them.
	Keys []string
}

// Changed says that this save changes data of a kind, and returns the kind's new
// number, which an answer can carry. Whoever listens hears of it when the save
// is on the disk, and never when it was taken back.
func (t *Tx) Changed(ctx context.Context, kind string, keys ...string) (uint64, error) {
	var n uint64
	err := t.own(func() error {
		return t.c.QueryRowContext(ctx, "insert into sqlitestore_numbers values(?, 1) on conflict do update set n = n + 1 returning n", kind).Scan(&n)
	})
	if err != nil {
		return 0, err
	}
	t.changes = append(t.changes, Change{Epoch: t.epoch, Kind: kind, Number: n, Keys: keys})
	return n, nil
}

// Numbers returns the epoch and the numbers of the kinds, from the same moment
// as every other query of the transaction. A kind nothing was saved for is 0.
func (t *Tx) Numbers(ctx context.Context, kinds ...string) (epoch string, n map[string]uint64, err error) {
	n = make(map[string]uint64, len(kinds))
	err = t.own(func() (err error) {
		for _, k := range kinds {
			var v uint64
			err = errors.Join(err, t.c.QueryRowContext(ctx, "select coalesce(max(n), 0) from sqlitestore_numbers where kind = ?", k).Scan(&v))
			n[k] = v
		}
		return err
	})
	return t.epoch, n, err
}

// own runs a statement on the store's own tables inside the app's transaction.
func (t *Tx) own(do func() error) error {
	if err := t.stands(); err != nil {
		return err
	}
	t.c.app.Store(false)
	defer t.c.app.Store(true)
	return t.note(do())
}

// listener hands the changes of the saves to one function, in their order and in
// a goroutine of its own, so that it can hold up no save.
type listener struct {
	mu    sync.Mutex
	queue []Change
	wake  chan struct{}
	over  bool
	done  chan struct{}
}

// OnSaved calls do with the changes of every save that is on the disk, in the
// order of the saves. Several saves can come in one call. There can be several
// listeners. A panic in do is logged and ends nothing.
//
// stop ends it: what was saved until then is told, and stop returns when the
// last call of do has. do does not call it. Closing the store ends every
// listener in the same way and waits for none.
func (d *DB) OnSaved(do func([]Change)) (stop func()) {
	l := &listener{wake: make(chan struct{}, 1), done: make(chan struct{})}
	go l.run(do, d.log)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.over {
		l.end()
	} else {
		d.listeners = append(d.listeners, l)
	}
	return func() {
		d.mu.Lock()
		d.listeners = slices.DeleteFunc(d.listeners, func(o *listener) bool { return o == l })
		d.mu.Unlock()
		l.end()
		<-l.done
	}
}

func (l *listener) add(c []Change) {
	l.mu.Lock()
	l.queue = append(l.queue, c...)
	l.mu.Unlock()
	l.signal()
}

func (l *listener) end() {
	l.mu.Lock()
	l.over = true
	l.mu.Unlock()
	l.signal()
}

func (l *listener) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *listener) run(do func([]Change), log func() *slog.Logger) {
	defer close(l.done)
	for range l.wake {
		l.mu.Lock()
		c, over := l.queue, l.over
		l.queue = nil
		l.mu.Unlock()
		if len(c) > 0 {
			call(do, c, log)
		}
		if over {
			return
		}
	}
}

func call(do func([]Change), c []Change, log func() *slog.Logger) {
	defer func() {
		if r := recover(); r != nil {
			log().LogAttrs(context.Background(), slog.LevelError, "sqlitestore.listener.panic", slogx.PanicAttrs(r)...)
		}
	}()
	do(c)
}

func (d *DB) tell(c []Change) {
	if len(c) == 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.listeners {
		l.add(c)
	}
}

func (d *DB) endListeners() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.listeners {
		l.end()
	}
	d.listeners = nil
}

func newEpoch() string { return rand.Text() }
