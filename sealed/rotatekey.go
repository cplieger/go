package sealed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"syscall"
	"time"
)

// RotateInput is what the rotate-key command runs on.
type RotateInput struct {
	// KeyFile is the app's key file, open and holding its lease. Required.
	KeyFile *KeyFile
	// Hooks holds every holder's re-seal hook, keyed by the holder's
	// name: 1 to 257 bytes of a-z, 0-9 and "._/-". At least one and at
	// most 4,096.
	Hooks map[string]ResealHook
}

// The command's exit codes, docs/rotation.md's exit table.
const (
	exitDone       = 0
	exitRefused    = 1
	exitUsage      = 2
	exitCheck      = 4
	exitUnfinished = 5
)

// errHookFailed stops a run whose hook answered an error or a negative
// count; the command names the hook, never the hook's error.
var errHookFailed = errors.New("sealed: re-seal hook failed")

// RunRotateKey is the rotate-key command. Run it only with the app stopped,
// from the host command that holds the app's store leases, so no running
// app seals under the old key while its hooks re-seal. It takes no
// argument, copies the key file before and after the rotation, runs every
// hook's Reseal once, and answers 5 while a hook still counts a value
// needing the previous key; RetireKey, never this, retires that key. It
// resumes an interrupted run, and runs one at a time with RetireKey on one
// KeyFile. Its cases, output and exit codes are in docs/rotation.md.
func RunRotateKey(ctx context.Context, in RotateInput, args []string, stdout, stderr io.Writer) int {
	hooks, err := rotateHooks(in, args)
	if err != nil {
		return report(stderr, err)
	}
	r := &rotateRun{kf: in.KeyFile, hooks: hooks, out: stdout}
	err = r.run(ctx)
	if r.dir != nil {
		r.dir.Close()
	}
	if err != nil {
		return report(stderr, err)
	}
	return exitDone
}

// namedHook is one entry of RotateInput.Hooks.
type namedHook struct {
	ResealHook
	name string
}

// rotateHooks checks in and args before any read, and returns in's hooks
// in name order.
func rotateHooks(in RotateInput, args []string) ([]namedHook, error) {
	switch {
	case len(args) > 0:
		return nil, stopWith(exitUsage, ErrMisuse, "rotate-key takes no argument")
	case in.KeyFile == nil:
		return nil, stopWith(exitUsage, ErrMisuse, "no KeyFile")
	case len(in.Hooks) == 0:
		return nil, stopWith(exitUsage, ErrMisuse, "no hook")
	case len(in.Hooks) > maxHooks:
		return nil, stopWith(exitUsage, ErrMisuse, fmt.Sprintf("%d hooks, over %d", len(in.Hooks), maxHooks))
	}
	hooks := make([]namedHook, 0, len(in.Hooks))
	for _, name := range slices.Sorted(maps.Keys(in.Hooks)) {
		h := in.Hooks[name]
		switch {
		case !validHolderName(name):
			return nil, stopWith(exitUsage, ErrMisuse, "hook name "+strconv.QuoteToASCII(name)+` is not 1 to 257 bytes of a-z, 0-9 and "._/-"`)
		case h.Pending == nil || h.Reseal == nil:
			return nil, stopWith(exitUsage, ErrMisuse, "hook "+name+": a nil function")
		}
		hooks = append(hooks, namedHook{ResealHook: h, name: name})
	}
	return hooks, nil
}

// rotateStopError ends a run: its exit code, the sentinel behind it, and the
// facts the command computed, which stderr prints in place of err's text,
// since sealed's errors carry the key file's path and a hook's is the
// holder's own.
type rotateStopError struct {
	err   error
	facts []string
	exit  int
}

func (s *rotateStopError) Error() string { return s.err.Error() }

func (s *rotateStopError) Unwrap() error { return s.err }

func stopWith(exit int, err error, facts ...string) error {
	return &rotateStopError{err: err, facts: facts, exit: exit}
}

// stopBefore stops a run at a step before rotate landed, where the key
// file is as it was: a refusal of what a path holds is exit 1, a copy that
// does not match exit 4, and any other failure exit 5, since the run may
// have written progress state.
func stopBefore(err error, facts ...string) error {
	if _, ok := errors.AsType[*rotateStopError](err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrCopyMismatch):
		return stopWith(exitCheck, err, facts...)
	case errors.Is(err, ErrKeyFileChanged), errors.Is(err, ErrUnsafeKeyFile),
		errors.Is(err, ErrKeyFileFormat), errors.Is(err, ErrNoKey):
		return stopWith(exitRefused, err, facts...)
	}
	return stopWith(exitUnfinished, err, facts...)
}

// stopAfter stops a run at a step once rotate landed: exit 5, whatever err.
func stopAfter(err error, facts ...string) error {
	if _, ok := errors.AsType[*rotateStopError](err); ok {
		return err
	}
	return stopWith(exitUnfinished, err, facts...)
}

// rotateFixes names each error the command prints, first match wins, with
// the fix docs/rotation.md gives for it.
var rotateFixes = []struct {
	err       error
	name, fix string
}{
	{ErrMisuse, "ErrMisuse", "run rotate-key with no argument. A wiring fault above is the mounting program's to fix"},
	{ErrNoKey, "ErrNoKey", "nothing to rotate: the app's first start creates the key"},
	{ErrUnopenable, "ErrUnopenable", "start the app, clear each value named above, stop the app and run rotate-key again"},
	{ErrRetireUnfinished, "ErrRetireUnfinished", "run the app's admin retire-key again, which takes the missing copy"},
	{ErrRotationUnknown, "ErrRotationUnknown", "the key file changed outside rotate-key and admin retire-key: docs/rotation.md says how to decide which key file is right"},
	{ErrCopyMismatch, "ErrCopyMismatch", "put back the copy named above from its off-host copy, or move aside one that holds other key IDs, then run rotate-key again"},
	{ErrResealIncomplete, "ErrResealIncomplete", "fix each holder named above, then run rotate-key again, which resumes"},
	{errHookFailed, "hook failed", "fix the hook named above, then run rotate-key again, which resumes"},
	{ErrNotDurable, "ErrNotDurable", "fix the disk, then run rotate-key again, which resumes"},
	{ErrKeyFileChanged, "ErrKeyFileChanged", "decide which key file is right and restore it with the app stopped (docs/durability.md), then run rotate-key again"},
	{ErrUnsafeKeyFile, "ErrUnsafeKeyFile", "make the key directory, the key file, the rotation directory and its files the app user's own and private, then run rotate-key again"},
	{ErrKeyFileFormat, "ErrKeyFileFormat", "restore the key file from its copy with the app stopped (docs/durability.md)"},
}

// report prints err to w, as its name, the facts and the fix, and returns
// its exit code.
func report(w io.Writer, err error) int {
	s, ok := errors.AsType[*rotateStopError](err)
	if !ok {
		s = &rotateStopError{err: err, exit: exitUnfinished}
	}
	name, fix := rotateFix(s.err)
	_, _ = fmt.Fprintf(w, "rotate-key: %s\n", name)
	for _, f := range s.facts {
		_, _ = fmt.Fprintf(w, "  %s\n", f)
	}
	_, _ = fmt.Fprintf(w, "fix: %s\n", fix)
	return s.exit
}

// rotateFix returns err's name and fix. An error that is none of
// rotateFixes' is named by its errno's text, which holds no path, or as
// stopped or an I/O error.
func rotateFix(err error) (name, fix string) {
	for _, f := range rotateFixes {
		if errors.Is(err, f.err) {
			return f.name, f.fix
		}
	}
	const again = "run rotate-key again, which resumes where it stopped"
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "stopped", again
	}
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return "I/O error: " + errno.Error(), again
	}
	return "I/O error", again
}

// rotateRun is one run of the command.
type rotateRun struct {
	out   io.Writer
	kf    *KeyFile
	dir   *rotationDir
	hooks []namedHook
}

func (r *rotateRun) say(format string, a ...any) {
	_, _ = fmt.Fprintf(r.out, format+"\n", a...)
}

// sayCopy prints a copy's name and the key IDs it holds.
func (r *rotateRun) sayCopy(name string, ids KeyIDs) {
	if ids.Previous == "" {
		r.say("copy %s: holds %s", name, ids.Current)
		return
	}
	r.say("copy %s: holds %s, %s", name, ids.Current, ids.Previous)
}

// run reads the live key IDs and the record and takes the first row of
// docs/rotation.md's case table that matches.
func (r *rotateRun) run(ctx context.Context) error {
	f := r.kf
	if f.st == nil {
		return stopWith(exitRefused, ErrNoKey)
	}
	f.st.opMu.Lock()
	defer f.st.opMu.Unlock()
	live := f.Sealer().KeyIDs()
	if live.Current == "" {
		return stopWith(exitRefused, ErrNoKey)
	}
	d, err := f.openRotationDir(false)
	if err != nil {
		return stopBefore(err, "the rotation directory")
	}
	r.dir = d
	var rec record
	found := false
	if d != nil {
		rec, found, err = d.readRecord(ctx)
		if errors.Is(err, errRecordFormat) {
			return stopWith(exitRefused, ErrRotationUnknown, liveFact(live), "record: not readable")
		}
		if err != nil {
			return stopBefore(err, "the rotation record")
		}
	}
	if live.Previous == "" {
		return r.oneKey(ctx, live.Current, &rec, found)
	}
	return r.twoKeys(ctx, live, &rec, found)
}

// oneKey takes the row for a key file holding x alone: rows 2, 3, 7 and 8.
func (r *rotateRun) oneKey(ctx context.Context, x string, rec *record, found bool) error {
	switch {
	case !found || (rec.state == stateDone && rec.newID == x):
		return r.fresh(ctx, x, false)
	case rec.state == stateRotating && rec.oldID == x && rec.newID == "":
		return r.fresh(ctx, x, true)
	case (rec.state == stateResealed || rec.state == stateRetired) && rec.newID == x:
		name := retiredPrefix + x
		ok, err := r.dir.checkCopy(ctx, name, KeyIDs{Current: x}, nil)
		switch {
		case err != nil:
			return stopBefore(err, "copy "+name)
		case !ok:
			return stopWith(exitRefused, ErrRetireUnfinished, "copy "+name+": missing")
		}
		return r.fresh(ctx, x, false)
	}
	return unknownStop(KeyIDs{Current: x}, rec)
}

// twoKeys takes the row for a key file holding live's two keys: rows 4, 5,
// 6 and 9.
func (r *rotateRun) twoKeys(ctx context.Context, live KeyIDs, rec *record, found bool) error {
	n, c := live.Current, live.Previous
	switch {
	case found && rec.state == stateRotating && rec.oldID == c && (rec.newID == "" || rec.newID == n):
		r.say("case: resumed after Rotate")
		return r.resume(ctx, rec, true)
	case found && rec.state == stateResealed && rec.oldID == c && rec.newID == n:
		return r.recheck(ctx, rec)
	case !found || (rec.state == stateDone && rec.newID == c):
		return r.adopt(ctx, live)
	}
	return unknownStop(live, rec)
}

// unknownStop is row 10: the key file and the record disagree.
func unknownStop(live KeyIDs, rec *record) error {
	fact := fmt.Sprintf("record: %s, old %s", stateWords[rec.state], rec.oldID)
	if rec.newID != "" {
		fact += ", new " + rec.newID
	}
	return stopWith(exitRefused, ErrRotationUnknown, liveFact(live), fact)
}

func liveFact(live KeyIDs) string {
	if live.Previous == "" {
		return "key file: current " + live.Current
	}
	return "key file: current " + live.Current + ", previous " + live.Previous
}

// fresh is rows 2 and 3: the pre-check, the before copy, the record,
// rotate, then resume's steps. rotating says the record already reads
// rotating with old c.
func (r *rotateRun) fresh(ctx context.Context, c string, rotating bool) error {
	if rotating {
		r.say("case: Rotate never landed")
	} else {
		r.say("case: fresh")
	}
	s := r.kf.Sealer()
	if err := r.precheck(ctx, ResealInput{Sealer: s, Before: s}, false); err != nil {
		return err
	}
	if r.dir == nil {
		d, err := r.kf.openRotationDir(true)
		if err != nil {
			return stopBefore(err, "the rotation directory")
		}
		r.dir = d
	}
	data, ids, err := r.kf.keyFileBytes(ctx)
	if err != nil {
		return stopBefore(err, "the key file")
	}
	name := beforePrefix + c
	ok, err := r.dir.checkCopy(ctx, name, ids, data)
	if err == nil && !ok {
		err = r.dir.takeCopy(ctx, name, data, ids)
	}
	if err != nil {
		return stopBefore(err, "copy "+name)
	}
	r.sayCopy(name, ids)
	rec := record{oldID: c, state: stateRotating}
	if !rotating {
		if err := r.dir.writeRecord(ctx, &rec); err != nil {
			return stopBefore(err, "the rotation record")
		}
	}
	if err := r.kf.rotate(ctx); err != nil {
		return stopBefore(err, "the key file")
	}
	return r.resume(ctx, &rec, false)
}

// resume is row 4, and the rest of rows 2, 3 and 9 once rotate landed:
// the new key's ID, the rotation time and the bound, the after copy, the before copy
// opened as Before, then the pre-check where precheck is set, the re-seal,
// the completion check and the record's resealed.
func (r *rotateRun) resume(ctx context.Context, rec *record, precheck bool) error {
	if rec.newID == "" {
		rec.newID, rec.rotated, rec.ttl = r.kf.Sealer().KeyIDs().Current, rotationTime(time.Now()), recordTTL(r.kf.LongestTTL())
		if err := r.dir.writeRecord(ctx, rec); err != nil {
			return stopAfter(err, "the rotation record")
		}
	}
	if err := r.afterCopy(ctx, rec.newID); err != nil {
		return err
	}
	in, err := r.input(ctx, rec.oldID)
	if err != nil {
		return err
	}
	if err := r.reseal(ctx, in, precheck); err != nil {
		return err
	}
	rec.state, rec.hooks = stateResealed, r.names()
	if err := r.dir.writeRecord(ctx, rec); err != nil {
		return stopAfter(err, "the rotation record")
	}
	r.sayRotated(rec.rotated)
	return nil
}

// recheck is rows 5 and 6: a rotation recorded complete, checked again, or
// its missing after copy taken.
func (r *rotateRun) recheck(ctx context.Context, rec *record) error {
	data, ids, err := r.kf.keyFileBytes(ctx)
	if err != nil {
		return stopAfter(err, "the key file")
	}
	name := afterPrefix + rec.newID
	ok, err := r.dir.checkCopy(ctx, name, ids, data)
	if err != nil {
		return stopAfter(err, "copy "+name)
	}
	if !ok {
		r.say("case: copy taken")
		if err = r.dir.takeCopy(ctx, name, data, ids); err != nil {
			return stopAfter(err, "copy "+name)
		}
		r.sayCopy(name, ids)
		r.sayRotated(rec.rotated)
		return nil
	}
	r.say("case: check again")
	in, err := r.input(ctx, rec.oldID)
	if err != nil {
		return err
	}
	if err := r.reseal(ctx, in, true); err != nil {
		return err
	}
	if names := r.names(); !slices.Equal(rec.hooks, names) {
		rec.hooks = names
		if err := r.dir.writeRecord(ctx, rec); err != nil {
			return stopAfter(err, "the rotation record")
		}
	}
	r.sayRotated(rec.rotated)
	return nil
}

// adopt is row 9: a rotation outside these verbs, taken up from a copy
// holding the old key alone, before-<old> or else retired-<old>, and then
// resumed. With neither it refuses, writing nothing.
func (r *rotateRun) adopt(ctx context.Context, live KeyIDs) error {
	c := live.Previous
	want := KeyIDs{Current: c}
	before := beforePrefix + c
	const place = "place the copy of the key file taken before that rotation there"
	missing := stopWith(exitRefused, ErrRotationUnknown, liveFact(live), "no copy "+before+" holding "+c+" alone: "+place)
	if r.dir == nil {
		return missing
	}
	ok, err := r.dir.checkCopy(ctx, before, want, nil)
	switch {
	case errors.Is(err, ErrCopyMismatch):
		return stopWith(exitRefused, ErrRotationUnknown, liveFact(live),
			"copy "+before+" is present and does not hold "+c+" alone: move it aside, then "+place)
	case err != nil:
		return stopBefore(err, "copy "+before)
	}
	if !ok {
		retired := retiredPrefix + c
		cp, found, err := r.dir.readCopy(ctx, retired)
		switch {
		case errors.Is(err, ErrCopyMismatch) || (err == nil && (!found || cp.ring.ids() != want)):
			return missing
		case err != nil:
			return stopBefore(err, "copy "+retired)
		}
		if err := r.dir.takeCopy(ctx, before, cp.data, want); err != nil {
			return stopAfter(err, "copy "+before)
		}
	}
	r.say("case: rotated outside rotate-key, adopted")
	r.sayCopy(before, want)
	rec := record{oldID: c, newID: live.Current, rotated: rotationTime(time.Now()), ttl: recordTTL(r.kf.LongestTTL()), state: stateRotating}
	if err := r.dir.writeRecord(ctx, &rec); err != nil {
		return stopAfter(err, "the rotation record")
	}
	return r.resume(ctx, &rec, true)
}

// afterCopy checks the after copy of the key file holding new as its
// current key, taking it where it is absent.
func (r *rotateRun) afterCopy(ctx context.Context, newID string) error {
	data, ids, err := r.kf.keyFileBytes(ctx)
	if err != nil {
		return stopAfter(err, "the key file")
	}
	name := afterPrefix + newID
	ok, err := r.dir.checkCopy(ctx, name, ids, data)
	if err == nil && !ok {
		err = r.dir.takeCopy(ctx, name, data, ids)
	}
	if err != nil {
		return stopAfter(err, "copy "+name)
	}
	r.sayCopy(name, ids)
	return nil
}

// input opens before-<old> read-only as Before, beside the live Sealer.
// The live Sealer is never Before once rotate landed: it follows the new
// key in place, so a holder on a derived Sealer would judge with the new
// derived key twice.
func (r *rotateRun) input(ctx context.Context, oldID string) (ResealInput, error) {
	name := beforePrefix + oldID
	before, err := r.dir.openCopy(ctx, name, KeyIDs{Current: oldID})
	if err != nil {
		return ResealInput{}, stopAfter(err, "copy "+name)
	}
	return ResealInput{Sealer: r.kf.Sealer(), Before: before}, nil
}

// reseal runs the pre-check where precheck is set, every hook's Reseal
// once, and the completion check, all once rotate landed.
func (r *rotateRun) reseal(ctx context.Context, in ResealInput, precheck bool) error {
	if precheck {
		if err := r.precheck(ctx, in, true); err != nil {
			return err
		}
	}
	for _, h := range r.hooks {
		n, err := h.Reseal(ctx, in)
		switch {
		case err != nil:
			return stopAfter(errHookFailed, "hook "+h.name+": Reseal answered an error")
		case n < 0:
			return stopAfter(errHookFailed, "hook "+h.name+": Reseal answered a negative count")
		}
		r.say("hook %s: re-sealed %d", h.name, n)
	}
	var facts []string
	for _, h := range r.hooks {
		p, fault := hookPending(ctx, h, in)
		if fault != "" {
			return stopAfter(errHookFailed, fault)
		}
		if p.Stale > 0 || len(p.Unopenable) > 0 {
			facts = append(facts, fmt.Sprintf("hook %s: stale %d, unopenable %d", h.name, p.Stale, len(p.Unopenable)))
		}
	}
	if len(facts) > 0 {
		return stopAfter(ErrResealIncomplete, facts...)
	}
	return nil
}

// precheck runs every hook's Pending and stops on a value that opens under
// no key, naming each, or a hook's fault: exit 1 and 4 before rotate, and
// 5 once it landed.
func (r *rotateRun) precheck(ctx context.Context, in ResealInput, rotated bool) error {
	var facts []string
	for _, h := range r.hooks {
		p, fault := hookPending(ctx, h, in)
		switch {
		case fault != "" && rotated:
			return stopAfter(errHookFailed, fault)
		case fault != "":
			return stopWith(exitCheck, errHookFailed, fault)
		}
		for _, ref := range p.Unopenable {
			facts = append(facts, "hook "+h.name+": "+strconv.QuoteToASCII(ref))
		}
	}
	switch {
	case len(facts) == 0:
		return nil
	case rotated:
		return stopAfter(ErrUnopenable, facts...)
	}
	return stopWith(exitRefused, ErrUnopenable, facts...)
}

// hookPending runs h's Pending; fault names h's error or negative count.
func hookPending(ctx context.Context, h namedHook, in ResealInput) (p ResealPending, fault string) {
	p, err := h.Pending(ctx, in)
	switch {
	case err != nil:
		return p, "hook " + h.name + ": Pending answered an error"
	case p.Stale < 0:
		return p, "hook " + h.name + ": Pending answered a negative count"
	}
	return p, ""
}

func (r *rotateRun) names() []string {
	names := make([]string, len(r.hooks))
	for i, h := range r.hooks {
		names[i] = h.name
	}
	return names
}

// sayRotated prints the rotation time and when the retire may run.
func (r *rotateRun) sayRotated(rotated int64) {
	at := time.Unix(rotated, 0).UTC().Format(time.RFC3339)
	r.say("rotated at %s; retire after this plus the larger of the recorded and live ttl bounds", at)
}

// rotationTime is the record's rotation time for a rotate seen at t: its
// Unix second rounded up, so the retire's wait never ends early while the
// wall clock does not step backward between a Seal and the rotation.
func rotationTime(t time.Time) int64 {
	s := t.Unix()
	if t.Nanosecond() != 0 {
		s++
	}
	return s
}
