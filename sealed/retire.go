package sealed

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// PendingCount reports how many of one holder's stored values still need
// the previous key, counting in the running app's open stores. It writes
// nothing, and counts neither expiring values nor values that open under
// no key. It judges each value as ResealPending's doc does, with in:
// in.Sealer is the running app's key file's Sealer and in.Before the
// before copy's, so a holder on a derived Sealer counts the values that
// open only under in.Before's Derive.
type PendingCount func(ctx context.Context, in ResealInput) (int, error)

// RetireInput is what RetireKey checks and retires.
type RetireInput struct {
	// KeyFile is the running app's key file. Required.
	KeyFile *KeyFile
	// Pending holds every holder's count, keyed by the holder's name in
	// RotateInput.Hooks. At least one and at most 4,096.
	Pending map[string]PendingCount
}

// RetireReport is what a RetireKey that answered nil did.
type RetireReport struct {
	// Retired is the key ID it removed; empty when an earlier call had
	// retired it and this one only finished its copy, or did nothing.
	Retired string
	Current string // the key ID that remains
	Copy    string // the post-retire copy's name in the rotation directory
}

// HolderCount is one holder's count, by its name in the hooks and counts
// maps.
type HolderCount struct {
	Holder string
	Count  int
}

// RetireRefusalError is a refusal of RetireKey: the condition is not met, and
// nothing was written. Err is the sentinel naming which one. Every field is
// a key ID, a time, a copy, a holder name or a count.
type RetireRefusalError struct {
	NotBefore time.Time // ErrRetireWait: when the wait ends
	// Err is ErrNoRotation, ErrRotationIncomplete, ErrCopyMismatch,
	// ErrRetireWait or ErrValuesPending.
	Err      error
	Current  string // live current key ID
	Previous string // live previous key ID, empty when none
	// Copy, for ErrCopyMismatch, names the copy that failed its check:
	// "before" for before-<old id>, "after" for after-<new id>, "retired"
	// for retired-<new id>.
	Copy string
	// Pending, for ErrValuesPending, holds in name order each holder whose
	// count is above zero, and each name in one map and not the other: -1
	// for a hook the record lists and the counts lack, 0 for a count the
	// record does not list.
	Pending []HolderCount
}

// refusalCodes are the wire codes of RetireRefusalError's sentinels.
var refusalCodes = []struct {
	err  error
	code string
}{
	{ErrNoRotation, "key_no_rotation"},
	{ErrRotationIncomplete, "key_rotation_incomplete"},
	{ErrCopyMismatch, "key_copy_mismatch"},
	{ErrRetireWait, "key_retire_wait"},
	{ErrValuesPending, "key_values_pending"},
}

// Error returns the sentinel's text and the refusal's facts.
func (e *RetireRefusalError) Error() string {
	var b strings.Builder
	if e.Err != nil {
		b.WriteString(e.Err.Error())
	} else {
		b.WriteString("sealed: retire refused")
	}
	b.WriteString(": current ")
	b.WriteString(strconv.Quote(e.Current))
	if e.Previous != "" {
		b.WriteString(", previous ")
		b.WriteString(strconv.Quote(e.Previous))
	}
	if e.Copy != "" {
		b.WriteString(", copy ")
		b.WriteString(strconv.Quote(e.Copy))
	}
	if !e.NotBefore.IsZero() {
		b.WriteString(", not before ")
		b.WriteString(e.NotBefore.UTC().Format(time.RFC3339Nano))
	}
	for _, p := range e.Pending {
		b.WriteString(", ")
		b.WriteString(strconv.Quote(p.Holder))
		b.WriteByte(' ')
		b.WriteString(strconv.Itoa(p.Count))
	}
	return b.String()
}

// Unwrap returns Err.
func (e *RetireRefusalError) Unwrap() error { return e.Err }

// Code returns the refusal's wire code: key_no_rotation,
// key_rotation_incomplete, key_copy_mismatch, key_retire_wait or
// key_values_pending, by Err; empty when Err is none of RetireRefusalError's
// sentinels.
func (e *RetireRefusalError) Code() string {
	for _, c := range refusalCodes {
		if errors.Is(e.Err, c.err) {
			return c.code
		}
	}
	return ""
}

// RetireKey retires the previous key of a rotation rotate-key completed,
// from the running app's admin verb. It refuses, writing nothing, until
// docs/rotation.md's "Retiring the previous key" holds, its wait the larger
// of the recorded bound and the KeyFile's WithLongestTTL, then retires the
// key in place, and copies the key file. A Sealer Derive made needs no
// rebuild, since it holds only the current key. A
// call after a stop finishes a retire write the KeyFile could not install,
// checking no condition again, and ends once the copy is checked to hold
// the current key alone. Calls on one KeyFile run one at a time.
func RetireKey(ctx context.Context, in RetireInput) (RetireReport, error) {
	names, err := retireNames(in)
	if err != nil {
		return RetireReport{}, err
	}
	f := in.KeyFile
	if f.st == nil {
		return RetireReport{}, ErrNoKey
	}
	f.st.opMu.Lock()
	defer f.st.opMu.Unlock()
	live := f.Sealer().KeyIDs()
	if live.Current == "" {
		return RetireReport{}, ErrNoKey
	}
	d, err := f.openRotationDir(false)
	if err != nil {
		return RetireReport{}, err
	}
	r := &retireRun{f: f, dir: d, live: live, in: in, names: names}
	if d != nil {
		defer d.Close()
		r.rec, r.found, err = d.readRecord(ctx)
		switch {
		case errors.Is(err, errRecordFormat):
			r.found = false
		case err != nil:
			return RetireReport{}, err
		}
	}
	if live.Previous == "" {
		return r.oneKey(ctx)
	}
	return r.twoKeys(ctx)
}

// retireNames checks in before any read, and returns its holder names in
// name order.
func retireNames(in RetireInput) ([]string, error) {
	switch {
	case in.KeyFile == nil:
		return nil, fmt.Errorf("%w: no KeyFile", ErrMisuse)
	case len(in.Pending) == 0:
		return nil, fmt.Errorf("%w: no holder", ErrMisuse)
	case len(in.Pending) > maxHooks:
		return nil, fmt.Errorf("%w: %d holders, over %d", ErrMisuse, len(in.Pending), maxHooks)
	}
	names := slices.Sorted(maps.Keys(in.Pending))
	for _, name := range names {
		switch {
		case !validHolderName(name):
			return nil, fmt.Errorf("%w: holder name %s is not 1 to 257 bytes of a-z, 0-9 and \"._/-\"", ErrMisuse, strconv.QuoteToASCII(name))
		case in.Pending[name] == nil:
			return nil, fmt.Errorf("%w: holder %s: a nil count", ErrMisuse, name)
		}
	}
	return names, nil
}

// retireRun is one RetireKey call: its key file, rotation directory (nil
// where none is), the live key IDs and the record, which found says was
// read and decoded.
type retireRun struct {
	f     *KeyFile
	dir   *rotationDir
	in    RetireInput
	live  KeyIDs
	names []string
	rec   record
	found bool
}

func (r *retireRun) refuse(err error) *RetireRefusalError {
	return &RetireRefusalError{Err: err, Current: r.live.Current, Previous: r.live.Previous}
}

// refuseCopy refuses ErrCopyMismatch for the copy named which, as
// RetireRefusalError.Copy names it.
func (r *retireRun) refuseCopy(which string) *RetireRefusalError {
	ref := r.refuse(ErrCopyMismatch)
	ref.Copy = which
	return ref
}

// oneKey is steps 1 and 2 for a key file holding one key: a retire landed
// when the record names it the new key past its re-seal.
func (r *retireRun) oneKey(ctx context.Context) (RetireReport, error) {
	n := r.live.Current
	if !r.found || r.rec.newID != n || r.rec.state < stateResealed {
		return RetireReport{}, r.refuse(ErrNoRotation)
	}
	return r.finish(ctx, "")
}

// twoKeys is steps 3 to 8 for a key file holding the new key and the old.
// A retire whose write this KeyFile could not install goes to its retry,
// since only the call that passed steps 4 to 6 makes that write.
func (r *retireRun) twoKeys(ctx context.Context) (RetireReport, error) {
	n, c := r.live.Current, r.live.Previous
	if !r.found || r.rec.state != stateResealed || r.rec.oldID != c || r.rec.newID != n {
		return RetireReport{}, r.refuse(ErrRotationIncomplete)
	}
	if !r.f.retiring() {
		if err := r.check(ctx); err != nil {
			return RetireReport{}, err
		}
	}
	if err := r.f.retire(ctx); err != nil {
		return RetireReport{}, err
	}
	r.rec.state = stateRetired
	if err := r.dir.writeRecord(ctx, &r.rec); err != nil {
		return RetireReport{}, err
	}
	return r.finish(ctx, c)
}

// check is steps 4 to 6: the after and retired copies, the wait and the
// counts. A retired copy is checked here because finish, past the write,
// can no longer refuse it.
func (r *retireRun) check(ctx context.Context) error {
	data, ids, err := r.f.keyFileBytes(ctx)
	if err != nil {
		return err
	}
	found, err := r.dir.checkCopy(ctx, afterPrefix+r.rec.newID, ids, data)
	switch {
	case errors.Is(err, ErrCopyMismatch) || (err == nil && !found):
		return r.refuseCopy("after")
	case err != nil:
		return err
	}
	_, err = r.dir.checkCopy(ctx, retiredPrefix+r.rec.newID, KeyIDs{Current: r.rec.newID}, nil)
	switch {
	case errors.Is(err, ErrCopyMismatch):
		return r.refuseCopy("retired")
	case err != nil:
		return err
	}
	wait := max(time.Duration(r.rec.ttl)*time.Second, r.f.LongestTTL())
	if notBefore := time.Unix(r.rec.rotated, 0).Add(wait); time.Now().Before(notBefore) {
		ref := r.refuse(ErrRetireWait)
		ref.NotBefore = notBefore
		return ref
	}
	before, err := r.dir.openCopy(ctx, beforePrefix+r.rec.oldID, KeyIDs{Current: r.rec.oldID})
	switch {
	case errors.Is(err, ErrCopyMismatch):
		return r.refuseCopy("before")
	case err != nil:
		return err
	}
	if diff := nameDiff(r.rec.hooks, r.names); len(diff) > 0 {
		ref := r.refuse(ErrValuesPending)
		ref.Pending = diff
		return ref
	}
	return r.count(ctx, ResealInput{Sealer: r.f.Sealer(), Before: before})
}

// nameDiff returns, in name order, each name in hooks, the record's, and
// not in counts as count -1, and each in counts and not in hooks as 0.
// Both are in name order.
func nameDiff(hooks, counts []string) []HolderCount {
	var diff []HolderCount
	i, j := 0, 0
	for i < len(hooks) || j < len(counts) {
		switch {
		case j == len(counts) || (i < len(hooks) && hooks[i] < counts[j]):
			diff = append(diff, HolderCount{Holder: hooks[i], Count: -1})
			i++
		case i == len(hooks) || counts[j] < hooks[i]:
			diff = append(diff, HolderCount{Holder: counts[j], Count: 0})
			j++
		default:
			i, j = i+1, j+1
		}
	}
	return diff
}

// count runs every holder's count with in, in name order, and refuses
// while one is above zero.
func (r *retireRun) count(ctx context.Context, in ResealInput) error {
	var pending []HolderCount
	for _, name := range r.names {
		n, err := r.in.Pending[name](ctx, in)
		switch {
		case err != nil:
			return fmt.Errorf("sealed: holder %s: %w", name, err)
		case n < 0:
			return fmt.Errorf("%w: holder %s: a negative count", ErrMisuse, name)
		case n > 0:
			pending = append(pending, HolderCount{Holder: name, Count: n})
		}
	}
	if len(pending) > 0 {
		ref := r.refuse(ErrValuesPending)
		ref.Pending = pending
		return ref
	}
	return nil
}

// finish is step 8: retired-<new>, checked to hold the new key alone, taken
// where absent, then the record's done. retired is the key ID this call
// retired, empty where an earlier one did; only then is a copy that does
// not match a refusal, since nothing was written yet.
func (r *retireRun) finish(ctx context.Context, retired string) (RetireReport, error) {
	n := r.live.Current
	name := retiredPrefix + n
	want := KeyIDs{Current: n}
	found, err := r.dir.checkCopy(ctx, name, want, nil)
	switch {
	case errors.Is(err, ErrCopyMismatch) && retired == "":
		return RetireReport{}, r.refuseCopy("retired")
	case err != nil:
		return RetireReport{}, err
	case !found:
		data, _, err := r.f.keyFileBytes(ctx)
		if err == nil {
			err = r.dir.takeCopy(ctx, name, data, want)
		}
		if err != nil {
			return RetireReport{}, err
		}
	}
	if r.rec.state != stateDone {
		r.rec.state = stateDone
		if err := r.dir.writeRecord(ctx, &r.rec); err != nil {
			return RetireReport{}, err
		}
	}
	return RetireReport{Retired: retired, Current: n, Copy: name}, nil
}
