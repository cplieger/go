package sqlitestore

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/sqlitestore/internal/silent"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
	"golang.org/x/sys/unix"
)

// plain takes the path out of an error of the operating system: error texts end
// in logs and answers.
func plain(err error) error { return filesafe.ReduceOSError(err) }

// sqliteMagic is how each file of SQLite begins.
const sqliteMagic = "SQLite format 3\x00"

// The kinds of file system that need a word, by statfs(2).
const (
	nfsMagic  = 0x6969
	smbMagic  = 0x517b
	cifsMagic = 0xff534d42
	smb2Magic = 0xfe534d42
	fuseMagic = 0x65735546
)

// kind refuses a network folder and says whether file numbers can change under
// a running system, as they do on FUSE.
func kind(dir string) (fuse bool, err error) {
	var s unix.Statfs_t
	if err := unix.Statfs(dir, &s); err != nil {
		return false, err
	}
	kind := uint32(s.Type) //nolint:gosec // a magic number of 32 bits, whatever type holds it
	switch kind {
	case nfsMagic, smbMagic, cifsMagic, smb2Magic:
		return false, ErrNetworkFolder
	}
	return kind == fuseMagic, nil
}

func room(dir string) (int64, error) {
	if free := testhook.FreeRoom.Load(); free != nil {
		return (*free)(), nil
	}
	var s unix.Statfs_t
	if err := unix.Statfs(dir, &s); err != nil {
		return 0, err
	}
	return int64(min(s.Bavail, 1<<40)) * s.Bsize, nil //nolint:gosec // bounded
}

// taken is what a file takes on the disk.
func taken(st fs.FileInfo) int64 {
	if sys, is := st.Sys().(*syscall.Stat_t); is {
		return sys.Blocks * 512
	}
	return st.Size()
}

// enough says whether a disk has room for so many bytes.
func enough(dir string, need int64) error {
	free, err := room(dir)
	if err == nil && free < need {
		err = fmt.Errorf("%w: %d MB are missing", ErrNoRoom, (need-free)>>20+1)
	}
	return err
}

func syncPath(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return plain(err)
	}
	return errors.Join(plain(f.Sync()), plain(f.Close()))
}

// syncFolder syncs a folder that may be on a share, some of which cannot do that.
func syncFolder(p string) error {
	err := syncPath(p)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) {
		return nil
	}
	return err
}

func exists(p string) (bool, error) {
	_, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, plain(err)
}

func remove(paths ...string) error {
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return plain(err)
		}
	}
	return nil
}

// unlink removes files so that the next sync of their folder makes it certain, also
// when they are gone already and the sync after that has failed.
func unlink(paths ...string) error {
	for _, p := range paths {
		if err := errors.Join(put(eof{}, p), remove(p)); err != nil {
			return err
		}
	}
	return nil
}

// makeDir makes a folder and those above it, and makes each certain in the one
// above. One that is there can be from a start that was cut short before that.
func makeDir(p string) error {
	up := filepath.Dir(p)
	if up == p {
		return nil
	}
	here, err := exists(p)
	if err == nil {
		err = makeDir(up)
	}
	if err == nil && !here {
		err = plain(os.Mkdir(p, 0o700))
	}
	if err != nil {
		return err
	}
	err = syncPath(up)
	switch {
	case here && !errors.Is(err, unix.EIO): // not every folder above lets itself be opened
		return nil
	case !here && err != nil: // made anew at the next try: after a failed sync a later one proves nothing
		return errors.Join(err, remove(p))
	}
	return err
}

// list returns the paths of what a folder holds that is so. A folder that is not
// there holds nothing.
func list(dir string, is func(name string) bool) (all []string, err error) {
	es, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	for _, e := range es {
		if is(e.Name()) {
			all = append(all, filepath.Join(dir, e.Name()))
		}
	}
	return all, plain(err)
}

func removeAll(p string) error     { return plain(os.RemoveAll(p)) }
func rename(from, to string) error { return plain(os.Rename(from, to)) }

// publish gives a file its name, and never takes that of another: two apps can have
// their backups in one folder.
func publish(from, to string) error {
	err := filesafe.RenameNoReplace(from, to)
	switch {
	case errors.Is(err, fs.ErrExist):
		return ErrExists
	case errors.Is(err, filesafe.ErrNoReplaceUnsupported): // a share that has not even a second name for a file
		// Whoever makes the empty file has the name.
		f, e := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(e, fs.ErrExist) {
			return ErrExists
		}
		if e != nil {
			return plain(e)
		}
		if e = errors.Join(f.Close(), os.Rename(from, to)); e != nil {
			e = errors.Join(plain(e), remove(to))
		}
		return e
	}
	return plain(err)
}

// put writes from into a new file at to and syncs it. One that is there goes first:
// when the sync of its folder has failed, no later one makes its name certain.
func put(from io.Reader, to string) error { return putUntil(context.Background(), from, to) }

func putUntil(ctx context.Context, from io.Reader, to string) error {
	return pour(ctx, to, func(f *os.File) (int64, error) { return io.CopyN(f, from, 16<<20) }) // the system copies it by itself, a piece at a time
}

// putFromShare is putUntil for a source that can stop answering.
func putFromShare(ctx context.Context, from io.Reader, to string) error {
	return pour(ctx, to, func(f *os.File) (int64, error) {
		return silent.Call(ctx, silent.Piece, func() (int64, error) { return io.CopyN(f, from, 1<<20) })
	})
}

// pour makes a file of pieces, until one is the last.
func pour(ctx context.Context, to string, piece func(f *os.File) (int64, error)) error {
	if err := remove(to); err != nil {
		return err
	}
	f, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return plain(err)
	}
	for err == nil {
		if err = ctx.Err(); err == nil {
			_, err = piece(f)
		}
	}
	if e := notEnd(err); e != nil {
		return errors.Join(plain(e), f.Close())
	}
	return errors.Join(plain(f.Sync()), plain(f.Close()))
}

// readable reads a file to its end: a place the disk cannot give back shows only
// then.
func readable(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return plain(err)
	}
	_, err = io.Copy(io.Discard, f)
	return errors.Join(asDamage(plain(err)), plain(f.Close()))
}

// sameBytes compares a copy with what it was made from. The system is told to
// forget the copy first, so that the disk or the share has to give it back.
func sameBytes(ctx context.Context, from, to string) error {
	a, err := os.Open(from)
	if err != nil {
		return plain(err)
	}
	defer a.Close()
	b, err := os.Open(to)
	if err != nil {
		return plain(err)
	}
	defer b.Close()
	// Where that is not to be had, what is in memory is compared.
	_ = unix.Fadvise(int(b.Fd()), 0, 0, unix.FADV_DONTNEED)
	const size = 1 << 20
	x, y := make([]byte, size), make([]byte, size)
	for {
		n, e1 := io.ReadFull(a, x)
		m, e2 := io.ReadFull(b, y)
		if e := errors.Join(notEnd(e1), notEnd(e2)); e != nil {
			return plain(e)
		}
		if !bytes.Equal(x[:n], y[:m]) {
			return errors.New("sqlitestore: the copy did not come back from its disk as it was written")
		}
		if n < size {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

func notEnd(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return nil
	}
	return err
}

// copyFile copies a file no connection has open: closing a second handle would
// drop SQLite's locks.
func copyFile(from, to string) error { return copyUntil(context.Background(), from, to) }

// copyUntil is copyFile, and ends with ctx.
func copyUntil(ctx context.Context, from, to string) error {
	f, err := os.Open(from)
	if err != nil {
		return plain(err)
	}
	return errors.Join(putUntil(ctx, f, to), plain(f.Close()))
}

// Each file is marked while an app has it open: application_id, in the file's
// header, is made from the file's number, and 0 after an orderly close.
const (
	headerSize = 100
	markAt     = 68
)

func markOf(p string) (int64, error) {
	var s unix.Stat_t
	if err := unix.Lstat(p, &s); err != nil {
		return 0, err
	}
	return int64(s.Ino&0x3fffffff | 0x40000000), nil //nolint:gosec // 31 bits
}

// readMark reads the mark without SQLite, so before a connection is open.
func readMark(p string) (int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, plain(err)
	}
	defer f.Close()
	return markIn(f)
}

func markIn(f io.ReaderAt) (int64, error) {
	h := make([]byte, headerSize)
	if n, err := f.ReadAt(h, 0); n < headerSize || string(h[:len(sqliteMagic)]) != sqliteMagic {
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, asDamage(plain(err))
		}
		return 0, ErrDamaged
	}
	return int64(binary.BigEndian.Uint32(h[markAt:])), nil
}

// freshLog writes what the log holds once more and syncs it. After a failed
// sync the system can show bytes that never reached the disk, and SQLite would
// take them for saved.
func freshLog(db string) error {
	p := walOf(db)
	st, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) || err == nil && st.Size() == 0 { // that it is empty has to be certain too
		return emptyLog(p)
	}
	if err != nil {
		return plain(err)
	}
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return plain(err)
	}
	buf := make([]byte, 1<<20)
	for at := int64(0); err == nil && at < st.Size(); at += int64(len(buf)) {
		var n int
		n, err = f.ReadAt(buf, at)
		if err == nil || errors.Is(err, io.EOF) {
			_, err = f.WriteAt(buf[:n], at)
		} else {
			err = asDamage(err)
		}
	}
	return errors.Join(plain(err), plain(f.Sync()), plain(f.Close()))
}

// dropLog is for a file with the mark 0, which holds everything. What lies beside it
// is of another one, as when a person has copied a backup over the file of an app
// that was cut off, or is left of an end whose last sync failed. Then the disk may
// not have that mark yet, and without the log its old one would mean a loss: so the
// first page is written once more before.
func dropLog(db string) error {
	st, err := os.Stat(walOf(db))
	if err == nil && st.Size() > 0 {
		err = headAgain(db)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return plain(err)
	}
	return emptyLog(walOf(db))
}

func headAgain(db string) error {
	f, err := os.OpenFile(db, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	b := make([]byte, headerSize)
	if _, err = f.ReadAt(b, 0); err == nil {
		_, err = f.WriteAt(b, 0)
	}
	return errors.Join(err, f.Sync(), f.Close())
}

// emptyLog puts an empty log in the place of what is there.
func emptyLog(p string) error { return put(eof{}, p) }

type eof struct{}

func (eof) Read([]byte) (int, error) { return 0, io.EOF }

// keepOut takes a lock that keeps SQLite from carrying the log into the file
// when its last connection closes. After a save whose end nobody knows, that
// copy could be cut short with the log already lost.
func keepOut(p string) (io.Closer, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, plain(err)
	}
	const sharedFirst, sharedSize = 0x40000002, 510 // SQLite, os.h
	l := unix.Flock_t{Type: unix.F_RDLCK, Whence: io.SeekStart, Start: sharedFirst, Len: sharedSize}
	if err := unix.FcntlFlock(f.Fd(), unix.F_OFD_SETLK, &l); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func walOf(db string) string { return db + "-wal" }
func shmOf(db string) string { return db + "-shm" }
func (s *Set) path(name string) string {
	return filepath.Join(s.c.Dir, name+".db")
}
