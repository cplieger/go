package sealed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// rotationSuffix names the rotation directory: the key file's path with it
// added, inside the key directory, so the running app's retire finds the
// record and the copies with no setting of its own.
const rotationSuffix = ".rotation"

// recordName names the rotation record inside the rotation directory.
const recordName = "record"

// The prefixes of the copies' names, each followed by a key ID.
const (
	beforePrefix  = "before-"
	afterPrefix   = "after-"
	retiredPrefix = "retired-"
)

// recordVersion is the record's first line.
const recordVersion = "sealed rotation 1"

// maxHolderName is the longest holder name: a bolttable qualified table
// name, a namespace ID, ".", and a table ID, each ID at most 128 bytes.
const maxHolderName = 257

// maxRecordTTL is the largest ttl a record holds: whole seconds a
// time.Duration holds, so RetireKey's wait cannot overflow.
const maxRecordTTL = math.MaxInt64 / int64(time.Second)

// maxHooks bounds a rotation's hooks, so every record fits maxRecordLen.
const maxHooks = 4096

// maxRecordLen bounds a record read: its fixed lines take under 256 bytes,
// and each hook line "hook <name>\n".
const maxRecordLen = 256 + maxHooks*(len("hook \n")+maxHolderName)

// errRecordFormat is the answer for a record this release does not read.
var errRecordFormat = errors.New("sealed: rotation record not readable")

// recordState is where a rotation stands, in the order its steps reach.
type recordState uint8

const (
	stateRotating recordState = iota + 1
	stateResealed
	stateRetired
	stateDone
)

// stateWords are the record's spellings of each state.
var stateWords = [...]string{
	stateRotating: "rotating",
	stateResealed: "resealed",
	stateRetired:  "retired",
	stateDone:     "done",
}

// record is the rotation record: the old key's ID; once rotate returned,
// the new key's ID, the rotation time and the offline key file's bound in
// whole seconds; the state; and the hooks the last re-seal ran.
type record struct {
	oldID   string
	newID   string
	hooks   []string
	rotated int64
	ttl     int64
	state   recordState
}

// encodeRecord returns r's record text, its hooks in name order.
func encodeRecord(r *record) []byte {
	b := append([]byte(recordVersion), '\n')
	b = fmt.Appendf(b, "old %s\n", r.oldID)
	if r.newID != "" {
		b = fmt.Appendf(b, "new %s\nrotated %d\nttl %d\n", r.newID, r.rotated, r.ttl)
	}
	b = fmt.Appendf(b, "state %s\n", stateWords[r.state])
	for _, h := range slices.Sorted(slices.Values(r.hooks)) {
		b = fmt.Appendf(b, "hook %s\n", h)
	}
	return b
}

// parseRecord returns the record data holds, or errRecordFormat naming the
// line it refused. A record has one spelling: encodeRecord's.
func parseRecord(data []byte) (record, error) {
	l := &recordLines{lines: bytes.Split(data, lf)}
	r, ok := l.head()
	if ok {
		ok = l.hookLines(&r)
	}
	if !ok || !r.consistent() || !bytes.Equal(encodeRecord(&r), data) {
		return record{}, fmt.Errorf("%w: line %d", errRecordFormat, l.n+1)
	}
	return r, nil
}

// recordLines reads a record's lines in order; n is the next line's index.
type recordLines struct {
	lines [][]byte
	n     int
}

// next returns the value of the next line when it is "<word> <value>".
// The last element, after the final line feed, is never a line.
func (l *recordLines) next(word string) (string, bool) {
	if l.n >= len(l.lines)-1 {
		return "", false
	}
	v, ok := bytes.CutPrefix(l.lines[l.n], []byte(word+" "))
	if !ok {
		return "", false
	}
	l.n++
	return string(v), true
}

// head reads the lines before the hook lines.
func (l *recordLines) head() (r record, ok bool) {
	if string(l.lines[0]) != recordVersion {
		return r, false
	}
	l.n = 1
	if r.oldID, ok = l.next("old"); !ok || !validKeyID(r.oldID) {
		return r, false
	}
	if r.newID, ok = l.next("new"); ok {
		if !validKeyID(r.newID) || r.newID == r.oldID {
			return r, false
		}
		v, _ := l.next("rotated")
		var err error
		if r.rotated, err = strconv.ParseInt(v, 10, 64); err != nil || r.rotated < 0 {
			return r, false
		}
		v, _ = l.next("ttl")
		if r.ttl, err = strconv.ParseInt(v, 10, 64); err != nil || r.ttl < 0 || r.ttl > maxRecordTTL {
			return r, false
		}
	}
	state, _ := l.next("state")
	i := slices.Index(stateWords[:], state)
	if state == "" || i < 0 {
		return r, false
	}
	r.state = recordState(i) //nolint:gosec // G115: i indexes stateWords, four entries
	return r, true
}

// hookLines reads the hook lines to the end: valid names, in name order,
// at most maxHooks.
func (l *recordLines) hookLines(r *record) bool {
	for l.n < len(l.lines)-1 {
		h, ok := l.next("hook")
		if !ok || !validHolderName(h) || len(r.hooks) == maxHooks || (len(r.hooks) > 0 && h <= r.hooks[len(r.hooks)-1]) {
			return false
		}
		r.hooks = append(r.hooks, h)
	}
	return true
}

// consistent reports whether r's fields fit its state: a rotating record
// holds no hook, and every later state follows a rotate and a re-seal of at
// least one hook.
func (r *record) consistent() bool {
	if r.state == stateRotating {
		return len(r.hooks) == 0
	}
	return r.newID != "" && len(r.hooks) > 0
}

// recordTTL returns the record's ttl for a bound d: its whole seconds
// rounded up, so the retire's wait never ends early, capped at
// maxRecordTTL, which no Seal's expiry, floored to the second, passes.
func recordTTL(d time.Duration) int64 {
	s := int64(d / time.Second)
	if d%time.Second != 0 {
		s++
	}
	return min(s, maxRecordTTL)
}

// validKeyID reports whether s is a key ID: 32 lowercase hex characters.
func validKeyID(s string) bool {
	return len(s) == 2*idLen && !strings.ContainsFunc(s, func(c rune) bool { return (c < '0' || c > '9') && (c < 'a' || c > 'f') })
}

// validHolderName reports whether s is a holder name: 1 to maxHolderName
// bytes of a-z, 0-9 and "._/-".
func validHolderName(s string) bool {
	return s != "" && len(s) <= maxHolderName && !strings.ContainsFunc(s, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < '0' || c > '9') && !strings.ContainsRune("._/-", c)
	})
}

// rotationDir is a KeyFile's rotation directory, opened through its key
// directory under its lease, which keeps every other KeyFile off the
// directory's names, for one RunRotateKey or RetireKey call.
type rotationDir struct {
	root *os.Root
	// log is the KeyFile's logger, nil for slog.Default() at each line.
	log *slog.Logger
	// told holds each name the call has judged a read of, logging its reach
	// where it was not nil, or whose write filesafe has reported, so the call
	// logs a finding once.
	told map[string]bool
	path string
}

// openRotationDir opens f's rotation directory, made through f's key
// directory with EnsurePrivateDirInRoot where it is absent and create is
// set; absent and create not set, it answers nil and nil. It refuses a
// symlink, a file or another user's directory (ErrUnsafeKeyFile), and needs
// f's key and lease (ErrNoKey). The caller closes what it returns.
func (f *KeyFile) openRotationDir(create bool) (*rotationDir, error) {
	if f.path == "" {
		return nil, errNoPath
	}
	st := f.st
	st.mu.Lock()
	defer st.mu.Unlock()
	if f.closingBegun() {
		return nil, f.closedErr()
	}
	if st.src.load() == nil || st.root == nil {
		return nil, ErrNoKey
	}
	if _, err := checkPinned(st.root, filepath.Dir(f.path)); err != nil {
		if merr := movedErr(f.path, err); merr != nil {
			return nil, merr
		}
		return nil, err
	}
	path := f.path + rotationSuffix
	at := rotationAt(path, "")
	name := filepath.Base(path)
	absent, ensured, err := st.findRotationDir(name, at, create)
	if err != nil || absent {
		return nil, err
	}
	root, err := st.openRotationRoot(name, at, ensured)
	if err != nil {
		return nil, err
	}
	return &rotationDir{root: root, log: st.log, told: make(map[string]bool), path: path}, nil
}

// openRotationRoot opens the rotation directory name in st's key directory,
// at at. Where ensured says the quiet ensure ran, filesafe reports the
// directory opened here, as in takeKeyDir. "/." makes name an inner
// component, which os.Root opens with O_DIRECTORY, so a FIFO put there
// after the check answers ENOTDIR instead of waiting.
func (st *fileState) openRotationRoot(name string, at place, ensured bool) (_ *os.Root, err error) {
	opened, err := st.root.OpenRoot(name + string(filepath.Separator) + ".")
	if err != nil {
		if _, derr := checkDataDirInRoot(st.root, name); refused(derr) {
			err = derr
		}
		return nil, pathErr(at, err)
	}
	defer func() {
		if ensured {
			_, _ = ensurePrivateDirInRoot(opened, ".", filesafe.WithLogger(st.log))
		}
		if err != nil {
			_ = opened.Close() // a directory opened read-only: its close loses nothing
		}
	}()
	reach, err := checkOpened(st.root, opened, name)
	if err != nil {
		return nil, pathErr(at, err)
	}
	if !ensured {
		logReach(st.log, reachRotationDir, reach)
	}
	return opened, nil
}

// findRotationDir checks the rotation directory name in st's key directory,
// at at, and makes it where it is absent and create is set. absent reports
// nothing there and nothing made; ensured, that EnsurePrivateDirInRoot ran,
// quiet, since openRotationDir has filesafe judge the directory it opens.
func (st *fileState) findRotationDir(name string, at place, create bool) (absent, ensured bool, err error) {
	_, err = checkDataDirInRoot(st.root, name)
	switch {
	case !noDir(err) && err != nil:
		return false, false, pathErr(at, err)
	case !noDir(err):
		return false, false, nil
	case !create:
		return true, false, nil
	}
	if _, err := ensurePrivateDirInRoot(st.root, name, discardFS); err != nil {
		return false, false, dirErr(at, err)
	}
	if _, err := checkDataDirInRoot(st.root, name); err != nil {
		return false, false, pathErr(at, err)
	}
	return false, true, nil
}

// checkOpened judges opened, the directory os.Root.OpenRoot opened at name
// in keyDir, on its own handle and returns its reach, once it is what is at
// that name now: the directory at name can change between the check before
// the open and the open, and OpenRoot follows a symlink inside keyDir.
func checkOpened(keyDir, opened *os.Root, name string) (*filesafe.Reach, error) {
	at, err := keyDir.Lstat(name)
	if err != nil {
		return nil, err
	}
	got, err := opened.Stat(".")
	if err != nil {
		return nil, err
	}
	if !os.SameFile(at, got) {
		return nil, filesafe.ErrRaced
	}
	return checkDataDirInRoot(opened, ".")
}

func (d *rotationDir) Close() { _ = d.root.Close() } // opened read-only: its close loses nothing

// tell logs the reach b read for the file at name in d, once per call: the
// first read that judged the file settles its name.
func (d *rotationDir) tell(name string, b *keyBytes) {
	if !b.judged || d.told[name] {
		return
	}
	d.told[name] = true
	file := reachRotationCopy
	if name == recordName {
		file = reachRotationRecord
	}
	logReach(d.log, file, b.reach)
}

// readRecord returns d's record; found is false where none is. A record
// this release does not read answers errRecordFormat.
func (d *rotationDir) readRecord(ctx context.Context) (r record, found bool, err error) {
	b := readBytes(ctx, d.root, d.at(recordName), int64(maxRecordLen))
	d.tell(recordName, &b)
	switch {
	case b.absent():
		return record{}, false, nil
	case b.refused != nil:
		return record{}, true, b.refused
	case errors.Is(b.err, filesafe.ErrFileTooLarge):
		return record{}, true, fmt.Errorf("%w: over %d bytes", errRecordFormat, maxRecordLen)
	case b.err != nil:
		return record{}, true, b.err
	}
	r, err = parseRecord(b.data)
	return r, true, err
}

// writeRecord replaces d's record with r.
func (d *rotationDir) writeRecord(ctx context.Context, r *record) error {
	return d.write(ctx, recordName, encodeRecord(r))
}

// write writes data at name in d, at 0600, and answers nil once filesafe
// reports it durable. filesafe reports the reach of a file it published, so
// a later read in the call logs none.
func (d *rotationDir) write(ctx context.Context, name string, data []byte) error {
	res, err := writeFileInRoot(ctx, d.root, name, data, filesafe.WithMode(0o600), filesafe.WithLogger(d.log))
	if err != nil {
		return pathErr(d.at(name), err)
	}
	d.told[name] = true
	if !res.Durable {
		return d.at(name).err(ErrNotDurable, "", nil)
	}
	return nil
}

// takeCopy writes data, the key file's bytes holding want's key IDs, as
// the copy at name, which must be absent: a copy present is never
// replaced (ErrCopyMismatch). It reads the copy back and answers nil once
// it holds data and want.
func (d *rotationDir) takeCopy(ctx context.Context, name string, data []byte, want KeyIDs) error {
	_, lerr := d.root.Lstat(name)
	switch {
	case lerr == nil:
		return d.at(name).err(ErrCopyMismatch, "already present", nil)
	case !noDir(lerr):
		return pathErr(d.at(name), lerr)
	}
	if err := d.write(ctx, name, data); err != nil {
		return err
	}
	found, err := d.checkCopy(ctx, name, want, data)
	if err == nil && !found {
		err = d.at(name).err(ErrCopyMismatch, "missing after its write", nil)
	}
	return err
}

// checkCopy answers nil when the copy at name holds want's key IDs and,
// where data is not nil, data's bytes; found is false, with a nil error,
// where nothing is at name.
func (d *rotationDir) checkCopy(ctx context.Context, name string, want KeyIDs, data []byte) (found bool, err error) {
	c, found, err := d.readCopy(ctx, name)
	if err != nil || !found {
		return found, err
	}
	if got := c.ring.ids(); got != want {
		return true, d.at(name).err(ErrCopyMismatch, fmt.Sprintf("holds %+v, want %+v", got, want), nil)
	}
	if data != nil && !bytes.Equal(c.data, data) {
		return true, d.at(name).err(ErrCopyMismatch, "differs from the key file", nil)
	}
	return true, nil
}

// openCopy opens the copy at name read-only, with no lease and no write,
// and returns its Sealer once it holds want's key IDs; a missing copy is
// ErrCopyMismatch.
func (d *rotationDir) openCopy(ctx context.Context, name string, want KeyIDs) (*Sealer, error) {
	c, found, err := d.readCopy(ctx, name)
	switch {
	case err != nil:
		return nil, err
	case !found:
		return nil, d.at(name).err(ErrCopyMismatch, "missing", nil)
	case c.ring.ids() != want:
		return nil, d.at(name).err(ErrCopyMismatch, fmt.Sprintf("holds %+v, want %+v", c.ring.ids(), want), nil)
	}
	src := new(keySource)
	src.ring.Store(c.ring)
	return &Sealer{src: src}, nil
}

// keyCopy is a copy read from the rotation directory: its bytes and ring.
type keyCopy struct {
	ring *ring
	data []byte
}

// readCopy reads the copy at name; found is false where nothing is there.
// A copy that is a symlink, not a regular file or another user's is refused
// as a key file is (ErrUnsafeKeyFile), and one that is not a key file this
// release reads is ErrCopyMismatch.
func (d *rotationDir) readCopy(ctx context.Context, name string) (c keyCopy, found bool, err error) {
	b := readKeyBytes(ctx, d.root, d.at(name))
	d.tell(name, &b)
	if b.absent() {
		return keyCopy{}, false, nil
	}
	r, err := b.ring()
	switch {
	case errors.Is(err, ErrKeyFileFormat):
		return keyCopy{}, true, fmt.Errorf("%w: %w", ErrCopyMismatch, err)
	case err != nil:
		return keyCopy{}, true, err
	}
	return keyCopy{ring: r, data: b.data}, true, nil
}

// at is the place of the record or copy at name in d.
func (d *rotationDir) at(name string) place {
	item := "copy " + name
	if name == recordName {
		item = name
	}
	return rotationAt(filepath.Join(d.path, name), item)
}

// keyFileBytes returns the bytes of the file f installed and its key IDs,
// read under f's lease and checked as a write checks them.
func (f *KeyFile) keyFileBytes(ctx context.Context) ([]byte, KeyIDs, error) {
	if f.path == "" {
		return nil, KeyIDs{}, errNoPath
	}
	st := f.st
	st.mu.Lock()
	defer st.mu.Unlock()
	if f.closingBegun() {
		return nil, KeyIDs{}, f.closedErr()
	}
	installed := st.src.load()
	switch {
	case installed == nil:
		return nil, KeyIDs{}, ErrNoKey
	case st.pending.set():
		return nil, KeyIDs{}, keyFileAt(f.path).err(ErrNotDurable, "holds a write this KeyFile did not install", nil)
	}
	b, lost, err := f.look(ctx)
	if err == nil {
		err = f.checkInstalled(&b, lost, installed)
	}
	if err != nil {
		return nil, KeyIDs{}, f.unlessClosing(err)
	}
	return b.data, installed.ids(), nil
}
