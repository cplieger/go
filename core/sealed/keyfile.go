package sealed

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// ErrKeyFile is a key file that is damaged or none of ours. There is no way
// to repair one: bring back a copy of it.
var ErrKeyFile = errors.New("is not a key file this version reads")

// KeyFile is the file with the app's key, or with two keys while the key is
// being changed.
type KeyFile struct {
	path    string
	sealer  *Sealer
	exposed bool
	mu      sync.Mutex // held for a change
}

// KeyFileFor opens the key file at path that the files data belong to, and
// makes one for a new app, where none of them is there yet. Beside data a
// missing key is an error that is fs.ErrNotExist: a new one would open nothing
// of it, so the copy of the old one must come back.
func KeyFileFor(path string, data ...string) (*KeyFile, error) {
	f, err := OpenKeyFile(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return f, err
	}
	for _, name := range data {
		if _, there := os.Lstat(name); !errors.Is(there, fs.ErrNotExist) {
			return nil, fmt.Errorf("the key file is missing, and %s cannot be read without it: bring back a copy of the key: %w", name, err)
		}
	}
	return CreateKeyFile(path)
}

// CreateKeyFile makes the key file at path, and its folder. One that is there
// is opened, never replaced. Call it only when there is surely no data yet,
// not when the key is merely missing: a new key opens nothing that exists. The
// log says when every user of the computer can read the key.
func CreateKeyFile(path string) (*KeyFile, error) {
	dir, err := filesafe.Private(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	lock, err := dir.Lock(ctx, filepath.Base(path)+".lock") // two starts at once make one key
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	f, err := open(dir, path)
	if !errors.Is(err, fs.ErrNotExist) {
		return f.told(), err
	}
	err = dir.Write(filepath.Base(path), encode(newKey()), 0o600)
	if err != nil {
		return nil, err
	}
	f, err = open(dir, path)
	return f.told(), err
}

// OpenKeyFile opens the key file at path. The error is fs.ErrNotExist when
// there is none; beside existing data that is a reason to stop, not to make a
// new one. It refuses a file or a folder that another user could have
// changed, and the log says when every user of the computer can read the key.
func OpenKeyFile(path string) (*KeyFile, error) {
	// Private would make a missing folder.
	if _, err := os.Lstat(filepath.Dir(path)); err != nil { //nolint:gosec // G703: the app's own setting
		return nil, err
	}
	dir, err := filesafe.Private(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	f, err := open(dir, path)
	return f.told(), err
}

// told logs once for each start what the owner of the computer should know.
func (f *KeyFile) told() *KeyFile {
	if f != nil && f.exposed {
		slog.Warn("every user of this computer can read the app's key; take away their right to it", "file", f.path)
	}
	return f
}

func open(dir *filesafe.Dir, path string) (*KeyFile, error) {
	file, err := dir.Open(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	refuse := func(err error) error { return &fs.PathError{Op: "open", Path: path, Err: err} }
	if err = filesafe.CheckPrivate(info); err != nil {
		return nil, refuse(err)
	}
	text, err := filesafe.ReadFrom(file, 512)
	if err != nil {
		return nil, err
	}
	keys, err := decode(text)
	if err != nil {
		return nil, refuse(err)
	}
	// A crash can leave the file in place but not yet on the disk. Nothing may
	// be sealed with a key that a power cut could take away.
	err = dir.Sync()
	if err != nil {
		return nil, err
	}
	return &KeyFile{path: path, sealer: newSealer(keys...), exposed: filesafe.OpenToAll(info)}, nil
}

// Sealer seals with the key of the file.
func (f *KeyFile) Sealer() *Sealer { return f.sealer }

// ID is [Sealer.ID] of the file's Sealer.
func (f *KeyFile) ID() string { return f.sealer.ID() }

// Has is [Sealer.Has] of the file's Sealer.
func (f *KeyFile) Has(id string) bool { return f.sealer.Has(id) }

// Exposed reports whether every user of the computer can read the key.
func (f *KeyFile) Exposed() bool { return f.exposed }

// Changing reports whether a change of the key was begun and not finished.
// Everything opens meanwhile; call Change again to finish it.
func (f *KeyFile) Changing() bool { return len(f.sealer.ring()) > 1 }

// Change gives the file a new key, or finishes a change that was begun.
//
// rewrite must write every value anew: open it with both, seal it with fresh,
// have it on the disk, make sure that everything opens with fresh alone, and
// leave no file behind that still needs the old key. After an interruption it
// is called again and finds some values new already. Only when it returns nil
// is the old key removed, for good: a value it left out is lost.
//
// The caller holds the locks of the data. Nothing else may use it meanwhile,
// this or another process, nor write in the key's folder: who still seals with
// the old key seals for nobody. When Change fails, everything still opens.
func (f *KeyFile) Change(ctx context.Context, rewrite func(ctx context.Context, both, fresh *Sealer) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	dir, err := filesafe.Private(filepath.Dir(f.path))
	if err != nil {
		return err
	}
	defer dir.Close()
	name := filepath.Base(f.path)
	lock, err := dir.TryLock(name + ".lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	// What a killed change left half written holds a key too.
	err = dir.Sweep(time.Nanosecond)
	if err != nil {
		return err
	}
	// Another process may have changed the file since it was opened.
	now, err := open(dir, f.path)
	if err != nil {
		return err
	}
	keys := now.sealer.ring()
	if len(keys) == 1 {
		keys = []key{newKey(), keys[0]}
		err = dir.Write(name, encode(keys...), 0o600)
		if err != nil {
			return err // the old key is in the file in any case, and goes on sealing
		}
	}
	f.sealer.set(keys...)
	if err = rewrite(ctx, newSealer(keys...), newSealer(keys[0])); err != nil {
		return fmt.Errorf("sealed: the change of the key is not finished: %w", err)
	}
	err = dir.Write(name, encode(keys[0]), 0o600)
	if errors.Is(err, filesafe.ErrNotSynced) {
		err = dir.Sync() // the file is right, only not yet safe from a power cut
	}
	if err != nil && !errors.Is(err, filesafe.ErrNotSynced) {
		return err
	}
	f.sealer.set(keys[0])
	if err != nil {
		return fmt.Errorf("sealed: the key is changed, but a power cut may bring the old one back beside it: %w", err)
	}
	return nil
}

// encode is the text of a key file. The words are the format's.
func encode(keys ...key) []byte {
	text := []byte("sealed-key/v1\n")
	for i, k := range keys {
		text = fmt.Appendf(text, "%s %s %x\n", []string{"current", "previous"}[i], k.id, k.secret.Reveal())
	}
	return text
}

// decode takes nothing but what encode writes, to the last byte. Its error
// names the line and never shows it, since it may hold a key.
func decode(text []byte) ([]key, error) {
	lines := strings.Split(string(text), "\n")
	if lines[0] != "sealed-key/v1" {
		return nil, fmt.Errorf("%w: line 1 names no format it knows", ErrKeyFile)
	}
	var keys []key
	for i, line := range lines[1:] {
		if line == "" || i == 2 {
			break
		}
		b, err := hex.DecodeString(line[strings.LastIndexByte(line, ' ')+1:])
		if err != nil || len(b) != keyLen {
			return nil, fmt.Errorf("%w: line %d holds no key", ErrKeyFile, i+2)
		}
		keys = append(keys, keyOf(b))
	}
	if len(keys) == 0 || !bytes.Equal(encode(keys...), text) || len(keys) == 2 && keys[0].id == keys[1].id {
		return nil, fmt.Errorf("%w: it was changed", ErrKeyFile)
	}
	return keys, nil
}
