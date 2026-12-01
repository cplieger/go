package callgate

import (
	"context"
	"time"

	"github.com/cplieger/go/masked"
)

const (
	// recordTimeout bounds a disable record's write, which outlives a caller
	// that walks away: the refusal it records already happened.
	recordTimeout = 10 * time.Second
	// saveRetry spaces the writes of a record the store would not take.
	saveRetry = time.Minute
)

// disableSave is a refused credential kept off in memory until its record
// is stored. It lives outside creds, so evicting the credential's memory
// never sends the key again, and a restart before the save loses it.
type disableSave struct {
	retry      *time.Timer
	credential masked.Secret
	reason     string
	key        [32]byte
	failed     bool // a write failed, so State says "(not stored)"
}

// recheck is a wait that ends at once, so admit checks the record again.
var recheck = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

// lockRecords takes the records lock, which serializes every store call:
// g.mu is never held across one, and is taken after this lock, never before.
func (g *Gate) lockRecords(ctx context.Context) error {
	select {
	case g.records <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *Gate) unlockRecords() { <-g.records }

// disable keeps b's credential off at once and returns the save its record
// needs; g.mu is held, and the caller runs save after unlocking.
func (g *Gate) disable(b *Binding, c *credState, reason string) *disableSave {
	g.dropSave()
	s := &disableSave{key: b.key, credential: b.credential, reason: reason}
	g.unstored = s
	c.failures, c.authUntil = 0, time.Time{}
	return s
}

// dropSave forgets the unstored refusal and its retry; g.mu is held.
func (g *Gate) dropSave() {
	if s := g.unstored; s != nil && s.retry != nil {
		s.retry.Stop()
	}
	g.unstored = nil
}

// save writes s's record, unless s was dropped meanwhile. A write that lands
// after s was dropped is deleted again, so a replaced credential's late
// write never refuses its replacement.
func (g *Gate) save(ctx context.Context, s *disableSave) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if err := g.lockRecords(ctx); err != nil {
		g.mu.Lock()
		g.saved(ctx, s, err)
		g.unlock()
		return
	}
	defer g.unlockRecords()
	g.mu.Lock()
	current, st, name := g.unstored == s && g.left() == nil, g.cfg.Disables, g.name
	g.mu.Unlock()
	if !current {
		return
	}
	fp, err := st.Hash(ctx, s.credential)
	if err == nil {
		err = st.PutDisable(ctx, Record{At: time.Now(), Gate: name, Fingerprint: fp, Reason: s.reason})
	}
	g.mu.Lock()
	stale := g.unstored != s
	if !stale {
		g.saved(ctx, s, err)
	}
	logger := g.logger
	g.unlock()
	if stale && err == nil {
		if err := st.DeleteDisable(ctx, name); err != nil {
			logger.ErrorContext(ctx, "callgate: a replaced credential's late disable record could not be deleted", "gate", name, "err", err)
		}
	}
}

// saved applies the end of s's write: a stored record is mirrored, a failed
// one is logged and retried after saveRetry; g.mu is held.
func (g *Gate) saved(ctx context.Context, s *disableSave, err error) {
	if g.unstored != s {
		return
	}
	if err == nil {
		g.unstored = nil
		g.setDisabled(&s.key, s.reason)
		if c := g.lookup(s.key); c != nil {
			c.checked = true
		}
		g.publish(time.Now())
		return
	}
	g.logger.ErrorContext(ctx, "callgate: the credential's disable record could not be written; it stays refused in memory, retried each minute, and a restart before a write lands sends it again", "gate", g.name, "err", err)
	s.failed = true
	s.retry = time.AfterFunc(saveRetry, func() { g.save(context.Background(), s) })
	g.publish(time.Now())
}

// checkRecord compares b's credential, on its first call, with the stored
// record. A nil error admits the call to the remaining rules.
func (b *Binding) checkRecord(ctx context.Context) error {
	g := b.g
	if b.credential.IsZero() {
		return nil
	}
	g.mu.Lock()
	checked := g.credential(b.key).checked
	g.mu.Unlock()
	if checked {
		return nil
	}
	if err := g.lockRecords(ctx); err != nil {
		return err
	}
	defer g.unlockRecords()
	g.mu.Lock()
	c := g.credential(b.key)
	checked, st, name, logger := c.checked, g.cfg.Disables, g.name, g.logger
	g.mu.Unlock()
	if checked {
		return nil
	}
	rec, found, err := st.Disable(ctx, name)
	if err != nil {
		logger.ErrorContext(ctx, "callgate: the credential's disable record could not be read", "gate", name, "err", err)
		return g.busy()
	}
	match := false
	if found {
		if match, err = st.Verify(ctx, rec.Fingerprint, b.credential); err != nil {
			logger.ErrorContext(ctx, "callgate: the credential could not be checked against its disable record", "gate", name, "err", err)
			return g.busy()
		}
	}
	g.mu.Lock()
	replaced := found && !match && b.key == g.latest
	g.mu.Unlock()
	if replaced {
		// The person replaced the refused credential.
		if err := st.DeleteDisable(ctx, name); err != nil {
			logger.ErrorContext(ctx, "callgate: a replaced credential's disable record could not be deleted", "gate", name, "err", err)
			return nil
		}
	}
	g.mu.Lock()
	defer g.unlock()
	switch {
	case match:
		g.setDisabled(&b.key, rec.Reason)
	case replaced:
		g.setDisabled(nil, "")
	}
	g.credential(b.key).checked = true
	g.publish(time.Now())
	return nil
}

// busy refuses a call whose record cannot be read or checked for busyWait.
func (g *Gate) busy() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refuse(CodeCredentialWait, time.Now().Add(busyWait))
}

// clearRecord is a passing Probe of credential: it deletes the stored record
// naming credential and drops an unstored refusal of it, reporting whether
// either went, then applies the success.
func (g *Gate) clearRecord(ctx context.Context, cfg *Config, credential masked.Secret) (bool, error) {
	if err := g.lockRecords(ctx); err != nil {
		return false, err
	}
	defer g.unlockRecords()
	deleted, err := g.deleteMatching(ctx, cfg.Disables, credential)
	if err != nil {
		return false, err
	}
	key := credential.Key()
	g.mu.Lock()
	defer g.unlock()
	if deleted {
		g.setDisabled(nil, "")
	}
	if s := g.unstored; s != nil && s.key == key && !credential.IsZero() {
		g.dropSave()
		deleted = true
	}
	if c := g.lookup(key); c != nil {
		c.authUntil = time.Time{}
	}
	g.succeeded(key)
	return deleted, nil
}

// deleteMatching deletes the stored record when it names credential; the
// records lock is held.
func (g *Gate) deleteMatching(ctx context.Context, st DisableStore, credential masked.Secret) (bool, error) {
	if credential.IsZero() {
		return false, nil
	}
	name := g.name
	rec, found, err := st.Disable(ctx, name)
	if err != nil || !found {
		return false, err
	}
	match, err := st.Verify(ctx, rec.Fingerprint, credential)
	if err != nil || !match {
		return false, err
	}
	return true, st.DeleteDisable(ctx, name)
}
