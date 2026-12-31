package callgate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/core/masked"
)

// recordTimeout bounds a disable record's write, which outlives a caller
// that walks away: the refusal it records already happened.
const recordTimeout = 10 * time.Second

// disableSave is a refused credential kept off in memory until its record
// is stored, or for the process when the write fails. It lives outside
// creds, so evicting the credential's memory never sends the key again, and
// a restart before the save loses it.
type disableSave struct {
	credential masked.Secret
	cause      disableCause
	key        [32]byte
	failed     bool // the write failed, so State says "(not stored)"
}

// recheck is a wait that ends at once, so admit checks the record again.
var recheck = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

// lockRecords takes the records lock, which serializes every store call:
// g.mu is never held across one, and is taken after this lock, never before.
func (g *Gate) lockRecords(ctx context.Context) error {
	select {
	case g.records <- struct{}{}:
		// A select with both cases ready picks at random, so an ended ctx
		// gives the lock back rather than reach the store.
		if err := ctx.Err(); err != nil {
			g.unlockRecords()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// unlockRecords releases the records lock, then delivers the states
// published under it, so an observer may call Forget.
func (g *Gate) unlockRecords() {
	<-g.records
	g.mu.Lock()
	drain := g.claimDrain()
	g.mu.Unlock()
	if drain {
		g.drain()
	}
}

// disable keeps b's credential off at once and returns the save its record
// needs, nil when it is stored or pending already; g.mu is held, and the
// caller runs save after unlocking.
func (g *Gate) disable(b *Binding, c *credState, cause disableCause) *disableSave {
	c.failures, c.authUntil, c.waitStatus = 0, time.Time{}, 0
	if c.disabled || g.unstored[b.key] != nil {
		return nil
	}
	s := &disableSave{key: b.key, credential: b.credential, cause: cause}
	g.unstored[b.key] = s
	return s
}

// dropSave forgets key's unstored refusal, reporting whether there was one;
// g.mu is held.
func (g *Gate) dropSave(key [32]byte) bool {
	if g.unstored[key] == nil {
		return false
	}
	delete(g.unstored, key)
	return true
}

// save tells that s's credential went off and writes its record, unless s was dropped or
// the gate left its Set meanwhile. It logs with no lock held, since a log handler may ask
// the gate.
func (g *Gate) save(ctx context.Context, s *disableSave) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	logger := g.logger()
	logger.ErrorContext(ctx, "callgate.credential.disabled", "gate", g.name, "status", s.cause.status,
		"detail", "it was refused "+strconv.Itoa(maxAuthFailures)+" times and is not sent any more, until it is tested or replaced")
	old, err := g.store(ctx, s)
	for _, r := range old.dropped {
		logger.WarnContext(ctx, "callgate.record.dropped", "detail", "over 64 refused credentials are on record: the oldest was dropped and may be sent again", "gate", g.name, "age", time.Since(r.At))
	}
	if old.err != nil {
		logger.WarnContext(ctx, "callgate.record.drop_failed", "detail", "over 64 refused credentials are on record, and the oldest could not be dropped; the next refusal tries it again", "gate", g.name, "err_class", storeErrClass(old.err))
	}
	if err != nil {
		logger.ErrorContext(ctx, "callgate.record.write_failed", "detail", "the credential stays refused until the app restarts, which sends it again", "gate", g.name, "err_class", storeErrClass(err))
	}
}

// logger is the gate's logger as Reconfigure last set it.
func (g *Gate) logger() *slog.Logger {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cfg.Logger
}

// pastCap is what became of the records over maxRecords: those dropped, and the
// error that kept the rest.
type pastCap struct {
	err     error
	dropped []Record
}

// store is save under its locks. Its error is that of a write that failed, nil
// when s no longer counts.
func (g *Gate) store(ctx context.Context, s *disableSave) (old pastCap, err error) {
	if err = g.lockRecords(ctx); err != nil {
		g.mu.Lock()
		defer g.unlock()
		return old, g.saved(s, err)
	}
	defer g.unlockRecords()
	g.mu.Lock()
	current, st := g.unstored[s.key] == s && g.left() == nil, g.cfg.Disables
	g.mu.Unlock()
	if !current {
		return old, nil
	}
	old, err = g.put(ctx, liveRecords{s: st, h: st}, s)
	g.mu.Lock()
	defer g.mu.Unlock()
	return old, g.saved(s, err)
}

// put adds s's record and then drops the oldest ones past maxRecords, so a write
// that fails loses none; one that cannot be dropped goes with the next. The
// records lock is held.
func (g *Gate) put(ctx context.Context, st liveRecords, s *disableSave) (old pastCap, err error) {
	fp, err := st.Hash(ctx, s.credential)
	if err != nil {
		return old, err
	}
	recs, err := st.Disables(ctx, g.storeName)
	if err != nil {
		return old, err
	}
	if err := st.PutDisable(ctx, g.storeName, Record{At: time.Now(), Fingerprint: fp, Reason: s.cause.reason, Status: s.cause.status}); err != nil {
		return old, err
	}
	byAge := slices.SortedFunc(slices.Values(recs), func(a, b Record) int { return a.At.Compare(b.At) })
	for _, r := range byAge[:max(0, len(byAge)-maxRecords+1)] {
		if old.err = st.DeleteDisable(ctx, g.storeName, r.Fingerprint); old.err != nil {
			break
		}
		old.dropped = append(old.dropped, r)
	}
	return old, nil
}

// saved applies the end of s's write: a stored record is mirrored, a failed one
// is kept off in memory, never written again, and its error answered unless s no
// longer counts; g.mu is held.
func (g *Gate) saved(s *disableSave, err error) error {
	if err == nil {
		if g.unstored[s.key] == s {
			delete(g.unstored, s.key)
		}
		g.setDisabled(s.key, true, s.cause)
		if c := g.lookup(s.key); c != nil {
			c.checked = true
		}
		g.publish(time.Now())
		return nil
	}
	if g.unstored[s.key] != s {
		return nil
	}
	s.failed = true
	g.publish(time.Now())
	return err
}

// msgRecordsUnread is the log line of a record check that could not read
// the store.
const msgRecordsUnread = "callgate.record.read_failed"

// errUnchecked is a record check that could not read or verify the store;
// checkRecord has logged it.
var errUnchecked = errors.New("callgate: the credential's disable records could not be checked")

// checkRecord compares b's credential with the stored records, at Bind and
// then on each call until one check succeeds under a live ctx. A nil error
// is a checked credential, the zero one, a released binding or a gate out
// of its Set, the last two left for admitOnce to refuse; errUnchecked is a
// store failure under a live ctx, and any other error is ctx's.
func (b *Binding) checkRecord(ctx context.Context) error {
	g := b.g
	if b.credential.IsZero() {
		return nil
	}
	g.mu.Lock()
	done := b.recall(ctx)
	g.mu.Unlock()
	if done {
		return nil
	}
	step, err := b.readRecord(ctx)
	if step == "" {
		return err
	}
	g.logger().ErrorContext(ctx, msgRecordsUnread, "gate", g.name, "step", step, "err_class", storeErrClass(err))
	return errUnchecked
}

// readRecord is checkRecord under the records lock. A store's failure under a live
// ctx comes with the step that failed, for checkRecord to log once the lock is given
// back.
func (b *Binding) readRecord(ctx context.Context) (step string, err error) {
	g := b.g
	if ended := g.lockRecords(ctx); ended != nil {
		return "", ended
	}
	defer g.unlockRecords()
	g.mu.Lock()
	done, st := b.recall(ctx), liveRecords{s: g.cfg.Disables, h: g.cfg.Disables}
	g.mu.Unlock()
	if done {
		return "", nil
	}
	recs, err := st.Disables(ctx, g.storeName)
	if err != nil {
		return unread(ctx, "read", err)
	}
	found, err := naming(ctx, st, recs, b.credential)
	if err != nil {
		return unread(ctx, "compare", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	c := g.credential(b.key)
	if len(found) > 0 {
		c.disabled, c.cause = true, disableCause{found[0].Reason, found[0].Status}
	}
	c.checked = true
	g.publish(time.Now())
	return "", nil
}

// recall reports b's record check done: its credential remembered as
// checked, b released or the gate out of its Set. Under a live ctx it marks
// a remembered credential most recently used, so the Binds made before the
// call's admission evict others first; it never creates one. g.mu is held.
func (b *Binding) recall(ctx context.Context) bool {
	g := b.g
	if b.released.Load() || g.left() != nil {
		return true
	}
	c := g.touch
	if ctx.Err() != nil {
		c = g.lookup
	}
	cred := c(b.key)
	return cred != nil && cred.checked
}

// unread is a record check's store failure: ctx's error alone once ctx has ended,
// which Bind logs, else step with err.
func unread(ctx context.Context, step string, err error) (string, error) {
	if cerr := ctx.Err(); cerr != nil {
		return "", cerr
	}
	return step, err
}

// naming returns the records of recs whose fingerprint is credential's.
func naming(ctx context.Context, st liveRecords, recs []Record, credential masked.Secret) ([]Record, error) {
	var found []Record
	for _, r := range recs {
		match, err := st.Verify(ctx, r.Fingerprint, credential)
		if err != nil {
			return nil, err
		}
		if match {
			found = append(found, r)
		}
	}
	return found, nil
}

// storeErrClass names err's class for a log line, since an adapter's error
// text can hold a path or a row.
func storeErrClass(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "context canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline exceeded"
	}
	return "store error"
}

// busy refuses a call whose record cannot be read or checked for busyWait,
// or answers ctx's error once ctx has ended.
func (g *Gate) busy(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return g.refuse(CodeCredentialWait, time.Now().Add(busyWait))
}

// clearRecord is a passing Probe of credential: it forgets credential's
// records, stored or not, reporting whether one went, then applies the
// success. The records of a gate that left its Set are the next one's of its
// key, so it leaves them alone. ended reports an exit on ctx's end, never on the store's own
// error.
func (g *Gate) clearRecord(ctx context.Context, cfg *Config, credential masked.Secret) (deleted, ended bool, err error) {
	err = g.lockRecords(ctx)
	if err != nil {
		return false, true, err
	}
	defer g.unlockRecords()
	g.mu.Lock()
	gone := g.left() != nil
	g.mu.Unlock()
	if gone {
		return false, false, nil
	}
	deleted, err = g.deleteNaming(ctx, liveRecords{s: cfg.Disables, h: cfg.Disables, ended: &ended}, credential)
	if err != nil {
		return false, ended, err
	}
	key := credential.Key()
	g.mu.Lock()
	defer g.mu.Unlock()
	err = endedUnless(ctx, deleted)
	if err != nil {
		return false, true, err
	}
	if !credential.IsZero() && g.clearMemory(key) {
		deleted = true
	}
	if c := g.lookup(key); c != nil {
		c.authUntil, c.fresh = time.Time{}, time.Now()
	}
	g.succeeded(key)
	return deleted, false, nil
}

// Forget forgets what the gate holds against credential: its disable records,
// stored or not yet stored, and the wait after a refusal with its count. So a
// credential the app replaced or deleted leaves the store, and one whose
// address a person corrected is sent again at once; one with nothing against
// it is nil. A store error is returned with the credential still refused in
// memory. A gate that left its Set answers ErrRemoved or ErrClosed and
// forgets nothing. A ctx that ends first starts no store call, changes
// nothing and answers its error, a credential with no record included; a
// delete that completed is applied and answers nil.
func (g *Gate) Forget(ctx context.Context, credential masked.Secret) error {
	if credential.IsZero() {
		return ctx.Err()
	}
	if err := g.lockRecords(ctx); err != nil {
		return err
	}
	defer g.unlockRecords()
	g.mu.Lock()
	left, st, cerr := g.left(), liveRecords{s: g.cfg.Disables, h: g.cfg.Disables}, ctx.Err()
	g.mu.Unlock()
	switch {
	case cerr != nil:
		return cerr
	case left != nil:
		return left
	}
	deleted, err := g.deleteNaming(ctx, st, credential)
	if err != nil {
		return fmt.Errorf("callgate: the credential's disable records could not be forgotten: %w", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := endedUnless(ctx, deleted); err != nil {
		return err
	}
	key := credential.Key()
	g.clearMemory(key)
	if c := g.lookup(key); c != nil {
		c.failures, c.authUntil, c.waitStatus, c.fresh = 0, time.Time{}, 0, time.Now()
	}
	g.publish(time.Now())
	return nil
}

// endedUnless is ctx's error once ctx has ended, unless deleted: a delete
// that completed is reconciled in memory, and with none an ended ctx changes
// nothing.
func endedUnless(ctx context.Context, deleted bool) error {
	if deleted {
		return nil
	}
	return ctx.Err()
}

// clearMemory drops key's unstored refusal and its mirror, reporting whether
// a refusal went; g.mu is held.
func (g *Gate) clearMemory(key [32]byte) bool {
	dropped := g.dropSave(key)
	if c := g.lookup(key); c != nil && c.disabled {
		dropped = true
	}
	g.setDisabled(key, false, disableCause{})
	return dropped
}

// deleteNaming deletes every stored record naming credential, reporting
// whether one went; the records lock is held.
func (g *Gate) deleteNaming(ctx context.Context, st liveRecords, credential masked.Secret) (bool, error) {
	return deleteStored(ctx, st, g.storeName, credential)
}

// ForgetRecord deletes credential's stored disable records under Service
// "/" key, the store name of key's gate in a Set of service, with no gate:
// for a key the Set no longer holds or no Set of this process added. hasher,
// the store's Hasher, matches each record's fingerprint to credential.
// service is in the code grammar and key in the Set key grammar; a
// credential with no record is nil, and an ended ctx answers as Forget's
// does. A key a Set holds is forgotten with Set.Forget, which also clears
// what its live gate remembers.
func ForgetRecord(ctx context.Context, store DisableStore, hasher Hasher, service, key string, credential masked.Secret) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !isCode(service) {
		return fmt.Errorf("callgate: ForgetRecord service %q is not one or more lowercase letters, digits and underscores", service)
	}
	if !isSetKey(key) {
		return fmt.Errorf("callgate: ForgetRecord key %q is not 1 to %d bytes of lowercase letters, digits, underscores, colons and slashes", key, maxKey)
	}
	deleted, err := deleteStored(ctx, liveRecords{s: store, h: hasher}, service+"/"+key, credential)
	if err != nil {
		return fmt.Errorf("callgate: the credential's disable records could not be forgotten: %w", err)
	}
	return endedUnless(ctx, deleted)
}

// deleteStored deletes every record under name whose fingerprint matches
// credential, reporting whether one went.
func deleteStored(ctx context.Context, st liveRecords, name string, credential masked.Secret) (bool, error) {
	if credential.IsZero() {
		return false, nil
	}
	recs, err := st.Disables(ctx, name)
	if err != nil {
		return false, err
	}
	found, err := naming(ctx, st, recs, credential)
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

// liveRecords is the gate's one way to its DisableStore and the Hasher that
// matches its fingerprints: no call starts once ctx has ended, which answers
// ctx's error instead.
type liveRecords struct {
	s DisableStore
	h Hasher
	// ended, when set, is told of an exit on ctx's end: a store's own error
	// can be a context error too.
	ended *bool
}

func (r liveRecords) live(ctx context.Context) error {
	err := ctx.Err()
	if err != nil && r.ended != nil {
		*r.ended = true
	}
	return err
}

func (r liveRecords) Disables(ctx context.Context, gate string) ([]Record, error) {
	if err := r.live(ctx); err != nil {
		return nil, err
	}
	return r.s.Disables(ctx, gate)
}

func (r liveRecords) PutDisable(ctx context.Context, gate string, rec Record) error {
	if err := r.live(ctx); err != nil {
		return err
	}
	return r.s.PutDisable(ctx, gate, rec)
}

func (r liveRecords) DeleteDisable(ctx context.Context, gate, fingerprint string) error {
	if err := r.live(ctx); err != nil {
		return err
	}
	return r.s.DeleteDisable(ctx, gate, fingerprint)
}

func (r liveRecords) Hash(ctx context.Context, credential masked.Secret) (string, error) {
	if err := r.live(ctx); err != nil {
		return "", err
	}
	return r.h.Hash(ctx, credential)
}

func (r liveRecords) Verify(ctx context.Context, fingerprint string, credential masked.Secret) (bool, error) {
	if err := r.live(ctx); err != nil {
		return false, err
	}
	return r.h.Verify(ctx, fingerprint, credential)
}
