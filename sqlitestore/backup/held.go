package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// heldFor is how long all backups stay after nobody could sign in. Else the night after it
// removes what somebody who had no say has chosen to remove.
const heldFor = 24 * time.Hour

// heldName lies beside the live files and not in one: that can be the damaged one, and a restore
// would bring back the note of another day.
const heldName = "keep-all.json"

// held is a time in which [Config.KeepAll] says true, and what comes after it.
type held struct {
	Over time.Time `json:"over,omitzero"` // when it has said false again
}

func (b *Backups) heldFile() string { return filepath.Join(b.c.Store.Dir, heldName) }

// readHeld takes over what an earlier start has written down. Most often it is a restart that ends
// the trouble, as when somebody puts the file with the key back.
func (b *Backups) readHeld() {
	text, err := os.ReadFile(b.heldFile())
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	b.held = new(held)
	if err == nil {
		err = json.Unmarshal(text, b.held)
	}
	if err != nil {
		*b.held = held{}
		b.c.log().Warn("backup.keep_all.unreadable", "error", err)
	}
}

// notice asks whether anybody could take back what goes now, and writes it down when that has
// changed, or when it could not be written before.
func (b *Backups) notice(ctx context.Context) {
	b.noticing.Lock()
	defer b.noticing.Unlock()
	is, now := b.c.KeepAll(), time.Now()
	b.mu.Lock()
	h := b.held
	switch {
	case is && (h == nil || !h.Over.IsZero()):
		h = &held{}
	case is, h == nil:
	case h.Over.IsZero(), h.Over.After(now): // or a clock was set back
		h = &held{Over: now}
	case now.Sub(h.Over) >= heldFor:
		h = nil
	}
	write := h != b.held || b.behind
	b.held, b.behind = h, false
	b.mu.Unlock()
	if !write {
		return
	}
	var err error
	if h == nil {
		err = forget(b.heldFile())
	} else if text, e := json.Marshal(h); e == nil { // it is a time and nothing else
		err = keep(ctx, b.heldFile(), text)
	}
	if err == nil {
		return
	}
	b.c.log().Warn("backup.keep_all.not_noted", "error", err)
	b.mu.Lock()
	b.behind = true
	b.mu.Unlock()
}

// keepsAll says that none is to be removed. What it hears it only remembers: the command on the
// server always keeps all, and that is no trouble of the app to write down.
func (b *Backups) keepsAll() bool {
	is := b.c.KeepAll()
	b.mu.Lock()
	defer b.mu.Unlock()
	if is && (b.held == nil || !b.held.Over.IsZero()) {
		b.held, b.behind = &held{}, true
	}
	return b.held != nil
}
