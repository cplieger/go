package callgate

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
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
	at         time.Time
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
// needs, nil when it is stored or pending already; g.mu is held, and the
// caller runs save after unlocking.
func (g *Gate) disable(b *Binding, c *credState, reason string) *disableSave {
	c.failures, c.authUntil = 0, time.Time{}
	if c.disabled || g.unstored[b.key] != nil {
		return nil
	}
	now := time.Now()
	if len(g.unstored) >= maxRecords {
		g.dropOldestSave(now)
	}
	s := &disableSave{at: now, key: b.key, credential: b.credential, reason: reason}
	g.unstored[b.key] = s
	return s
}

// dropOldestSave forgets the oldest unstored refusal, whose credential may
// then be sent again; g.mu is held.
func (g *Gate) dropOldestSave(now time.Time) {
	var oldest *disableSave
	for _, s := range g.unstored {
		if oldest == nil || s.at.Before(oldest.at) {
			oldest = s
		}
	}
	g.dropSave(oldest.key)
	g.logger.Warn("callgate: past 64 unstored refusals the oldest was dropped, and its credential may be sent again", "gate", g.name, "age", now.Sub(oldest.at))
}

// dropSave forgets key's unstored refusal and its retry, reporting whether
// there was one; g.mu is held.
func (g *Gate) dropSave(key [32]byte) bool {
	s := g.unstored[key]
	if s == nil {
		return false
	}
	if s.retry != nil {
		s.retry.Stop()
	}
	delete(g.unstored, key)
	return true
}

// save writes s's record, unless s was dropped or the gate left its Set
// meanwhile.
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
	current, st, logger := g.unstored[s.key] == s && g.left() == nil, g.cfg.Disables, g.logger
	g.mu.Unlock()
	if !current {
		return
	}
	err := g.put(ctx, st, logger, s)
	g.mu.Lock()
	g.saved(ctx, s, err)
	g.unlock()
}

// put adds s's record, first dropping the oldest records while the gate
// holds maxRecords; the records lock is held.
func (g *Gate) put(ctx context.Context, st DisableStore, logger *slog.Logger, s *disableSave) error {
	fp, err := st.Hash(ctx, s.credential)
	if err != nil {
		return err
	}
	recs, err := st.Disables(ctx, g.storeName)
	if err != nil {
		return err
	}
	now := time.Now()
	byAge := slices.SortedFunc(slices.Values(recs), func(a, b Record) int { return a.At.Compare(b.At) })
	for _, r := range byAge[:max(0, len(byAge)-maxRecords+1)] {
		if err := st.DeleteDisable(ctx, g.storeName, r.Fingerprint); err != nil {
			return err
		}
		logger.WarnContext(ctx, "callgate: past 64 disable records the oldest was dropped, and its credential is no longer refused", "gate", g.name, "age", now.Sub(r.At))
	}
	return st.PutDisable(ctx, g.storeName, Record{At: now, Fingerprint: fp, Reason: s.reason})
}

// saved applies the end of s's write: a stored record is mirrored, a failed
// one is logged and retried after saveRetry; g.mu is held.
func (g *Gate) saved(ctx context.Context, s *disableSave, err error) {
	if err == nil {
		if g.unstored[s.key] == s {
			delete(g.unstored, s.key)
		}
		g.setDisabled(s.key, true, s.reason)
		if c := g.lookup(s.key); c != nil {
			c.checked = true
		}
		g.publish(time.Now())
		return
	}
	if g.unstored[s.key] != s {
		return
	}
	g.logger.ErrorContext(ctx, "callgate: the credential's disable record could not be written; it stays refused in memory, retried each minute, and a restart before a write lands sends it again", "gate", g.name, "err", err)
	s.failed = true
	s.retry = time.AfterFunc(saveRetry, func() { g.save(context.Background(), s) })
	g.publish(time.Now())
}

// checkRecord compares b's credential, on its first call, with the stored
// records. A nil error admits the call to the remaining rules.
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
	checked, st, logger := g.credential(b.key).checked, g.cfg.Disables, g.logger
	g.mu.Unlock()
	if checked {
		return nil
	}
	recs, err := st.Disables(ctx, g.storeName)
	if err != nil {
		logger.ErrorContext(ctx, "callgate: the credential's disable records could not be read", "gate", g.name, "err", err)
		return g.busy()
	}
	found, err := naming(ctx, st, recs, b.credential)
	if err != nil {
		logger.ErrorContext(ctx, "callgate: the credential could not be checked against its disable records", "gate", g.name, "err", err)
		return g.busy()
	}
	g.mu.Lock()
	defer g.unlock()
	c := g.credential(b.key)
	if len(found) > 0 {
		c.disabled, c.reason = true, found[0].Reason
	}
	c.checked = true
	g.publish(time.Now())
	return nil
}

// naming returns the records of recs whose fingerprint is credential's.
func naming(ctx context.Context, h Hasher, recs []Record, credential masked.Secret) ([]Record, error) {
	var found []Record
	for _, r := range recs {
		match, err := h.Verify(ctx, r.Fingerprint, credential)
		if err != nil {
			return nil, err
		}
		if match {
			found = append(found, r)
		}
	}
	return found, nil
}

// busy refuses a call whose record cannot be read or checked for busyWait.
func (g *Gate) busy() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refuse(CodeCredentialWait, time.Now().Add(busyWait))
}

// clearRecord is a passing Probe of credential: it forgets credential's
// records, stored or not, reporting whether one went, then applies the
// success.
func (g *Gate) clearRecord(ctx context.Context, cfg *Config, credential masked.Secret) (bool, error) {
	if err := g.lockRecords(ctx); err != nil {
		return false, err
	}
	defer g.unlockRecords()
	deleted, err := g.deleteNaming(ctx, cfg.Disables, credential)
	if err != nil {
		return false, err
	}
	key := credential.Key()
	g.mu.Lock()
	defer g.unlock()
	if !credential.IsZero() && g.clearMemory(key) {
		deleted = true
	}
	if c := g.lookup(key); c != nil {
		c.authUntil = time.Time{}
	}
	g.succeeded(key)
	return deleted, nil
}

// Forget deletes credential's disable records, stored or not yet stored, so
// a credential the app replaced or deleted is no longer refused and leaves
// the store; one with no record is nil. A store error is returned with the
// credential still refused in memory. A gate that left its Set answers
// ErrRemoved or ErrClosed and forgets nothing.
func (g *Gate) Forget(ctx context.Context, credential masked.Secret) error {
	if credential.IsZero() {
		return nil
	}
	if err := g.lockRecords(ctx); err != nil {
		return err
	}
	defer g.unlockRecords()
	g.mu.Lock()
	left, st := g.left(), g.cfg.Disables
	g.mu.Unlock()
	if left != nil {
		return left
	}
	if _, err := g.deleteNaming(ctx, st, credential); err != nil {
		return fmt.Errorf("callgate: the credential's disable records could not be forgotten: %w", err)
	}
	g.mu.Lock()
	defer g.unlock()
	g.clearMemory(credential.Key())
	g.publish(time.Now())
	return nil
}

// clearMemory drops key's unstored refusal and its mirror, reporting whether
// a refusal went; g.mu is held.
func (g *Gate) clearMemory(key [32]byte) bool {
	dropped := g.dropSave(key)
	if c := g.lookup(key); c != nil && c.disabled {
		dropped = true
	}
	g.setDisabled(key, false, "")
	return dropped
}

// deleteNaming deletes every stored record naming credential, reporting
// whether one went; the records lock is held.
func (g *Gate) deleteNaming(ctx context.Context, st DisableStore, credential masked.Secret) (bool, error) {
	return deleteStored(ctx, st, st, g.storeName, credential)
}

// ForgetRecord deletes credential's stored disable records under the store
// name of key's gate in a Set of service, Service "/" key, with no gate: for
// a key the Set no longer holds, or one no Set of this process has added,
// such as an account removed before a restart. hasher is the store's Hasher,
// which matches each record's fingerprint to credential. service is in the
// code grammar and key in the Set key grammar; a credential with no record
// is a nil no-op. A key a Set holds is forgotten with Set.Forget, which also
// clears what its live gate remembers.
func ForgetRecord(ctx context.Context, store DisableStore, hasher Hasher, service, key string, credential masked.Secret) error {
	if !isCode(service) {
		return fmt.Errorf("callgate: ForgetRecord service %q is not one or more lowercase letters, digits and underscores", service)
	}
	if !isSetKey(key) {
		return fmt.Errorf("callgate: ForgetRecord key %q is not 1 to %d bytes of lowercase letters, digits, underscores, colons and slashes", key, maxKey)
	}
	if _, err := deleteStored(ctx, store, hasher, service+"/"+key, credential); err != nil {
		return fmt.Errorf("callgate: the credential's disable records could not be forgotten: %w", err)
	}
	return nil
}

// deleteStored deletes every record under name whose fingerprint h matches
// to credential, reporting whether one went.
func deleteStored(ctx context.Context, st DisableStore, h Hasher, name string, credential masked.Secret) (bool, error) {
	if credential.IsZero() {
		return false, nil
	}
	recs, err := st.Disables(ctx, name)
	if err != nil {
		return false, err
	}
	found, err := naming(ctx, h, recs, credential)
	if err != nil {
		return false, err
	}
	for _, r := range found {
		if err := st.DeleteDisable(ctx, name, r.Fingerprint); err != nil {
			return false, err
		}
	}
	return len(found) > 0, nil
}
