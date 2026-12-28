package unpack

import (
	"archive/tar"
	"archive/zip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/unpack/internal/seal"
)

// Report counts what one [Extract] call wrote.
type Report struct {
	// Entries counts the archive's entries and the parent directories created for them, as MaxEntries does.
	Entries int64
	// Bytes counts the file content written, as MaxBytes does for written content.
	Bytes int64
}

// Extract writes src, an archive in format f (Tar, TarGz, TarBz2, TarXz, TarZstd or Rar, read from src's current
// position, or Zip), into root, which no other process may write during the call. It refuses names leaving root or
// crossing a symlink, taken names, device and other special entries, symlinks leaving root and hard links to anything
// but a regular file this call extracted. Before the first entry it refuses a root already holding a symlink that could
// leave it, so every symlink in the tree, at every step, keeps each path inside it.
//
// Files keep their mtime with modes clamped to 0o755, owner read and write added and owner execute added when any
// execute bit is set; directories are 0o755. A setuid or setgid bit is dropped. A file system that refuses to change a
// mode keeps the one it gave.
//
// The archive is whole once Extract returns nil: a tar has its two closing blocks, a zip the size and checksum of each
// entry, and a compressed stream its own end and checksum. Zip needs an [*os.File] or a src with ReadAt and Size, and
// its central directory, methods and declared sizes are checked before any entry is written. TarXz, TarZstd and Rar
// need an [Option]. A crossed limit is a [*LimitError]; on error the Report is zero and the partial tree is the caller's to
// remove.
func Extract(ctx context.Context, root *os.Root, src io.Reader, f Format, l Limits, opts ...Option) (Report, error) {
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	if err := l.validate(); err != nil {
		return Report{}, err
	}
	if !f.archive() {
		return Report{}, errors.New("unpack: Extract takes Tar, TarGz, TarBz2, TarXz, TarZstd, Zip or Rar; use Decompress for a single-file stream")
	}
	ds, err := apply(opts)
	if err != nil {
		return Report{}, err
	}
	x := &extractor{dst: root, b: &budget{ctxErr: ctx.Err, lim: l, f: f}, dirs: map[string]bool{}, files: map[string]bool{}}
	switch err = checkTree(ctx, root); {
	case err != nil:
	case f == Zip:
		err = x.unzip(src)
	default:
		err = x.untar(ctx, src, ds)
	}
	if err != nil {
		return Report{}, err
	}
	return Report{Entries: x.b.entries, Bytes: x.b.written}, nil
}

// maxLinkTarget bounds a zip symlink entry's content, its target text.
const maxLinkTarget = 4096

// extractor is one extraction's state. dirs holds every directory it has created or checked to be a real one and
// files every name of a regular file it created: no entry can later replace either, because every create refuses an
// existing name. entry is the current archive entry's ordinal, the only way an error names an entry.
type extractor struct {
	dst   *os.Root
	b     *budget
	dirs  map[string]bool
	files map[string]bool
	zip   io.ReaderAt // the zip's pinned view, which member reads
	entry int64
}

// next starts the archive's next entry, charging it against MaxEntries.
func (x *extractor) next() error {
	x.entry++
	return x.b.entry()
}

// refused refuses the current entry.
func (x *extractor) refused(why reason) error { return refuse(x.entry, why) }

// dest reduces a destination failure on the current entry.
func (x *extractor) dest(err error) error { return destFailed(x.entry, err) }

// untar extracts a tar stream, decoded from src by format.
func (x *extractor) untar(ctx context.Context, src io.Reader, ds decoders) error {
	t, err := openTar(ctx, x.b, src, ds, seal.Call{What: seal.All})
	if err != nil {
		return err
	}
	defer func() { _ = t.Close() }()
	for {
		hdr, err := t.next()
		if end(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := x.next(); err != nil {
			return err
		}
		if err := x.b.name(x.entry, hdr.Name); err != nil {
			return err
		}
		if err := x.tarEntry(hdr, t.tr); err != nil {
			return err
		}
	}
}

// tarEntry writes one tar entry. A sparse member's map is read by archive/tar before its header reaches here; that
// read is bounded by the stream's MaxBytes meter and archive/tar's own metadata ceiling, and its logical size is
// checked here before any content is read.
func (x *extractor) tarEntry(hdr *tar.Header, body io.Reader) error {
	if hdr.Typeflag == tar.TypeXGlobalHeader {
		return nil // archive-wide metadata (git archive's commit id), no file
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
		return x.dir(hdr.Name)
	case tar.TypeReg, tar.TypeGNUSparse:
		if err := x.b.declared(hdr.Size); err != nil {
			return err
		}
		return x.file(hdr.Name, hdr.FileInfo().Mode(), hdr.ModTime, body)
	case tar.TypeSymlink:
		return x.symlink(hdr.Name, hdr.Linkname)
	case tar.TypeLink:
		return x.hardlink(hdr.Name, hdr.Linkname)
	case tar.TypeChar, tar.TypeBlock:
		return x.refused("device entries are refused")
	case tar.TypeFifo:
		return x.refused("FIFO entries are refused")
	case seal.FlagEncrypted:
		return x.refused("the entry is encrypted")
	default:
		return x.refused("entries of an unsupported type are refused")
	}
}

func (x *extractor) unzip(src io.Reader) error {
	ra, size, err := x.randomAccess(src)
	if err != nil {
		return err
	}
	zr, view, err := openZip(x.b, ra, size)
	if err != nil {
		return err
	}
	x.zip = view
	if err := x.preflight(zr.File); err != nil {
		return err
	}
	for _, f := range zr.File {
		if err := x.b.ctxErr(); err != nil {
			return err
		}
		if err := x.next(); err != nil {
			return err
		}
		if err := x.zipEntry(f); err != nil {
			return err
		}
	}
	return nil
}

// sizedReaderAt is a zip source that knows its size.
type sizedReaderAt interface {
	io.ReaderAt
	Size() int64
}

// randomAccess returns src as the zip source Extract reads, through sourceAt, and its size.
func (x *extractor) randomAccess(src io.Reader) (io.ReaderAt, int64, error) {
	switch s := src.(type) {
	case sizedReaderAt:
		return &sourceAt{r: s, ctxErr: x.b.ctxErr}, s.Size(), nil
	case *os.File:
		fi, err := s.Stat()
		if err != nil {
			return nil, 0, x.b.project(err)
		}
		return &sourceAt{r: s, ctxErr: x.b.ctxErr}, fi.Size(), nil
	}
	return nil, 0, errors.New("unpack: Zip needs an *os.File or a source with ReadAt and Size")
}

// preflight checks the zip's members before any entry opens: each method, each declared size against MaxEntryBytes
// and their sum against MaxBytes. The meters on the content still bound what is read.
func (x *extractor) preflight(files []*zip.File) error {
	var sum int64 // at most MaxBytes, so MaxBytes-sum cannot wrap
	for i, f := range files {
		if err := method(f, int64(i)+1); err != nil {
			return err
		}
		size := declaredSize(f.UncompressedSize64)
		if err := x.b.declared(size); err != nil {
			return err
		}
		if size > x.b.lim.MaxBytes-sum {
			return x.b.limit(MaxBytes, x.b.lim.MaxBytes)
		}
		sum += size
	}
	return nil
}

// zipEntry writes one zip entry by its whole type: a directory name suffix or attribute bits that name two types at
// once are refused, not read as a directory.
func (x *extractor) zipEntry(f *zip.File) error {
	mode := f.Mode()
	switch mode.Type() {
	case fs.ModeDir:
		if f.UncompressedSize64 != 0 {
			return x.refused("a directory entry has content")
		}
		return x.dir(f.Name)
	case fs.ModeSymlink:
		target, err := x.zipLink(f)
		if err != nil {
			return err
		}
		return x.symlink(f.Name, target)
	case 0:
		r, err := member(x.b, x.zip, f)
		if err != nil {
			return err
		}
		return x.file(f.Name, mode, f.Modified, r)
	case fs.ModeDevice, fs.ModeDevice | fs.ModeCharDevice:
		return x.refused("device entries are refused")
	case fs.ModeNamedPipe:
		return x.refused("FIFO entries are refused")
	default:
		return x.refused("entries of an unsupported or conflicting type are refused")
	}
}

// zipLink reads a zip symlink entry's target, refusing one over maxLinkTarget bytes.
func (x *extractor) zipLink(f *zip.File) (string, error) {
	r, err := member(x.b, x.zip, f)
	if err != nil {
		return "", err
	}
	b, err := io.ReadAll(io.LimitReader(x.b.content(r, false), maxLinkTarget+1)) // the meters' errors are the call's own
	if err != nil {
		return "", err
	}
	if len(b) > maxLinkTarget {
		return "", x.refused("the symlink target is over 4096 bytes")
	}
	return string(b), nil
}

// fileMode is the mode a regular file entry lands with.
func fileMode(archived fs.FileMode) fs.FileMode {
	m := archived.Perm()&0o755 | 0o600
	if archived&0o111 != 0 {
		m |= 0o700
	}
	return m
}

func (x *extractor) dir(name string) error {
	rel, err := x.prepare(name)
	if err != nil || rel == "." || x.dirs[rel] {
		return err
	}
	fi, err := x.dst.Lstat(rel)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return x.dest(x.mkdir(rel))
	case err != nil:
		return x.dest(err)
	case !fi.IsDir():
		return x.refused("the name is already taken")
	}
	x.dirs[rel] = true
	return nil
}

func (x *extractor) mkdir(rel string) error {
	if err := x.dst.Mkdir(rel, 0o755); err != nil {
		return err
	}
	// Mkdir's mode passes through the umask; the tree's must not depend on it. A file system that refuses the change
	// keeps its own mode.
	_ = x.dst.Chmod(rel, 0o755)
	x.dirs[rel] = true
	return nil
}

// file writes a regular file entry, its content metered against MaxEntryBytes and MaxBytes. Its archived
// modification time is applied because timestamp-validated caches (CPython's .pyc files) compare against it.
func (x *extractor) file(name string, mode fs.FileMode, mtime time.Time, body io.Reader) error {
	rel, err := x.prepare(name)
	if err != nil {
		return err
	}
	if rel == "." {
		return x.refused("the name is the destination itself")
	}
	f, err := x.dst.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode(mode))
	if err != nil {
		return x.dest(err)
	}
	x.files[rel] = true
	// The content's errors are the call's own; the file's are reduced by dest.
	_, err = io.Copy(destWriter{f: f, x: x}, x.b.content(body, true))
	_ = f.Chmod(fileMode(mode)) // as in mkdir
	if cerr := f.Close(); err == nil {
		err = x.dest(cerr)
	}
	if err == nil && !mtime.IsZero() {
		err = x.dest(x.dst.Chtimes(rel, time.Time{}, mtime))
	}
	return err
}

// destWriter is a destination file whose write errors are reduced by dest.
type destWriter struct {
	f *os.File
	x *extractor
}

func (w destWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	return n, w.x.dest(err)
}

// symlink writes a symlink entry whose target passes linkInside. Its parents are real directories, created or
// checked by prepare, so the verdict on the text holds wherever the link is read from: with checkTree's verdict on
// the links already there, every symlink in the tree passes linkInside where it is, which keeps every path that
// resolves inside the tree. A link's leading ".." climb the real directories that hold it, no higher than the tree's
// top, and each link met below is judged where it is too.
func (x *extractor) symlink(name, target string) error {
	rel, err := x.prepare(name)
	if err != nil {
		return err
	}
	if rel == "." {
		return x.refused("the name is the destination itself")
	}
	if !linkInside(rel, target) {
		return x.refused("the symlink target is not a canonical relative path inside the destination")
	}
	return x.dest(x.dst.Symlink(target, rel))
}

// hardlink links name to old only when old is a regular file this call created, by its first name or by another link.
// Root.Link does not follow old, and no entry can replace it, so the link is to that file.
func (x *extractor) hardlink(name, old string) error {
	rel, err := x.prepare(name)
	if err != nil {
		return err
	}
	oldRel, err := x.local(old)
	if err != nil || !x.files[oldRel] {
		return x.refused("the hard link target is not a regular file this call extracted")
	}
	if err := x.dst.Link(oldRel, rel); err != nil {
		return x.dest(err)
	}
	x.files[rel] = true
	return nil
}

// maxName is Linux's PATH_MAX. A PAX record can carry a far longer name, whose every component would become a
// directory.
const maxName = 4096

// local cleans an entry name into dst's form, refusing one that leaves dst.
func (x *extractor) local(name string) (string, error) {
	if len(name) > maxName {
		return "", x.refused("the name is over 4096 bytes")
	}
	rel := path.Clean(name)
	if name == "" || rel != "." && !filepath.IsLocal(rel) {
		return "", x.refused("the name leaves the destination")
	}
	return rel, nil
}

// prepare returns name's path in dst, creating its missing parents. A parent that is a symlink is refused even when
// it stays inside dst, because os.Root follows in-root links and the entry would land somewhere its name does not
// say.
func (x *extractor) prepare(name string) (string, error) {
	rel, err := x.local(name)
	if err != nil {
		return "", err
	}
	dir := path.Dir(rel)
	if dir == "." || x.dirs[dir] {
		return rel, nil
	}
	for end := 0; end < len(dir); {
		if i := strings.IndexByte(dir[end+1:], '/'); i >= 0 {
			end += 1 + i
		} else {
			end = len(dir)
		}
		if err := x.parent(dir[:end]); err != nil {
			return "", err
		}
	}
	return rel, nil
}

// parent makes sure p, a parent of the current entry, is a real directory, creating it when it is missing.
func (x *extractor) parent(p string) error {
	if x.dirs[p] {
		return nil
	}
	fi, err := x.dst.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// A created parent counts as an entry, or a few deep names would make directories past the entry limit.
		if cerr := x.b.entry(); cerr != nil {
			return cerr
		}
		return x.dest(x.mkdir(p))
	case err != nil:
		return x.dest(err)
	case fi.Mode()&fs.ModeSymlink != 0:
		return x.refused("a parent is a symlink")
	case !fi.IsDir():
		return x.refused("a parent is not a directory")
	}
	x.dirs[p] = true
	return nil
}

// linkInside reports whether target is a relative path, canonical but for "." and empty elements, whose leading
// ".." climb no higher than the link name's own directory depth. With every parent a real directory, such a link
// resolves inside the tree whatever is created later, because the verdict reads only the text and depth.
func linkInside(name, target string) bool {
	// A cleaned path holds ".." only as leading elements: Clean removes every name/.. pair, so equality also refuses
	// a ".." after a name. "." and empty elements (./x, x//y, x/) resolve as the cleaned form does.
	clean := path.Clean(target)
	if target == "" || path.IsAbs(target) || clean != withoutDots(target) {
		return false
	}
	ups := 0
	for rest := clean; rest == ".." || strings.HasPrefix(rest, "../"); rest = strings.TrimPrefix(rest[2:], "/") {
		ups++
	}
	return ups <= strings.Count(path.Clean(name), "/")
}

// withoutDots is p with its "." and empty elements dropped, "." when none is left.
func withoutDots(p string) string {
	kept := slices.DeleteFunc(strings.Split(p, "/"), func(e string) bool { return e == "" || e == "." })
	if len(kept) == 0 {
		return "."
	}
	return strings.Join(kept, "/")
}

// checkTree judges every symlink already in dst where it is, before the first entry: each must pass linkInside, the
// rule symlink relies on. It stops once ctx is done.
func checkTree(ctx context.Context, dst *os.Root) error {
	return fs.WalkDir(dst.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			return destFailed(0, err)
		}
		if d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		target, err := dst.Readlink(name)
		if err != nil {
			return destFailed(0, err)
		}
		if !linkInside(name, target) {
			return refuse(0, "a symlink already in the destination has a target that is not a canonical relative path inside it")
		}
		return nil
	})
}
