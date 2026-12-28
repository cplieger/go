package unpack

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"strconv"

	"github.com/cplieger/go/unpack/internal/seal"
)

// Entry is one entry of an archive, as the archive declares it.
type Entry struct {
	// Name is the entry's name as the archive spells it, unchecked: it is not a safe path.
	Name string
	// Size is the declared size of the content, and Packed what it takes in the archive. -1 says that the archive names
	// none, as a tar never does for Packed. A Rar can hold a file without a Size, which is not Regular: nobody can read it.
	Size, Packed int64
	// Dir reports a directory, and Regular a regular file, the only kind [Pick] reads. An Encrypted one it refuses.
	Dir, Regular, Encrypted bool

	solid bool // it builds on those before it, in a Rar
}

// File is one file that [Pick] read: its content, or why it could not be read.
type File struct {
	Err  error
	Data []byte
}

// Pick returns files of the archive in src, size bytes long. It calls choose once with every entry in archive order,
// and reads the entries at the indexes that choose returns, in one way through the archive and another behind each broken
// file of a Rar. The files come back in the order of these indexes. An error of choose is Pick's own answer.
//
// An error says that not one chosen file could be read: it is what ended the call, or else the first file's. Else each
// file has its content or an error of its own. The list comes first and has to reach the archive's end, so a compressed
// tar that is damaged anywhere gives no file, nor does a solid Rar that cannot be unpacked to its end. Behind the list a
// broken file costs no other, but in a solid Rar it costs the solid ones behind it. When choose names none, there is no
// file and no error.
//
// The format is known by the first bytes: every tar format, Zip and Rar, these two also behind something else as in a
// self-extracting archive. Input that is none of them is [ErrNotArchive], also a compressed file that holds no tar, and
// a tar without an entry, which is nothing but zeros. MaxBytes bounds the chosen files together, by the sizes in the list
// before the first one is read. A tar is walked twice, once for the list and once up to the last chosen entry, and all
// that both walks read counts too. MaxEntryBytes bounds a chosen entry alone, so a large file beside it does no harm. A
// name over 4096 bytes is refused, and all names together stay under 64 MiB.
//
// The content is whole and has the archive's own checksum where a Zip or a Rar gives one, but for the BLAKE2 one of a
// Rar, which is not checked. Of the rest of the archive Pick promises nothing. src must not change during the call.
func Pick(ctx context.Context, src io.ReaderAt, size int64, l Limits, choose func([]Entry) ([]int, error), opts ...Option) ([]File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := l.validate(); err != nil {
		return nil, err
	}
	if size < 0 {
		return nil, errors.New("unpack: Pick needs a size of zero or more")
	}
	ds, err := apply(opts)
	if err != nil {
		return nil, err
	}
	p := &picker{src: &sourceAt{r: src, ctxErr: ctx.Err}, size: size, choose: choose, b: &budget{ctxErr: ctx.Err, lim: l}}
	f, sure, err := p.format()
	if err != nil {
		return nil, err
	}
	p.b.f = f
	if f != Zip {
		return p.tar(ctx, ds)
	}
	files, err := p.zip()
	if sure || !errors.Is(err, errNoContainer) {
		return files, err
	}
	at, err := p.rarBehind()
	if err != nil {
		return nil, err
	}
	if !at || ds[seal.Rar] == nil {
		return nil, ErrNotArchive
	}
	p.b.f = Rar
	return p.tar(ctx, ds)
}

type picker struct {
	src    *sourceAt
	b      *budget
	choose func([]Entry) ([]int, error)
	size   int64
}

// format names what src holds by its first bytes. sure is false for a guess at Zip, which the end of src decides.
func (p *picker) format() (f Format, sure bool, err error) {
	head := make([]byte, min(p.size, 512))
	if err := readAt(p.src, head, 0); err != nil {
		return 0, false, err
	}
	starts := func(at int, magic string) bool {
		return len(head) >= at+len(magic) && string(head[at:at+len(magic)]) == magic
	}
	switch {
	case starts(0, "PK\x03\x04"), starts(0, "PK\x05\x06"):
		return Zip, true, nil
	case starts(0, "\x1f\x8b"):
		return TarGz, true, nil
	case starts(0, "BZh") && starts(4, "1AY&SY"):
		return TarBz2, true, nil
	case starts(0, "\xfd7zXZ\x00"):
		return TarXz, true, nil
	case starts(0, "\x28\xb5\x2f\xfd"), starts(1, "\x2a\x4d\x18") && head[0]&0xf0 == 0x50: // a frame, or one to skip
		return TarZstd, true, nil
	case starts(0, rarSig):
		return Rar, true, nil
	case tarBlock(head):
		return Tar, true, nil
	}
	return Zip, false, nil
}

// rarSig begins every RAR since RAR 1.5.
const rarSig = "Rar!\x1a\x07"

// rarBehind reports whether a RAR begins in the first MiB, as far as its readers look for one.
func (p *picker) rarBehind() (bool, error) {
	head := make([]byte, min(p.size, 1<<20+int64(len(rarSig))))
	if err := readAt(p.src, head, 0); err != nil {
		return false, err
	}
	return bytes.Contains(head, []byte(rarSig)), nil
}

// chosen asks for the entries to read and checks the answer.
func (p *picker) chosen(list []Entry) ([]int, error) {
	answer, err := p.choose(list)
	if err != nil {
		return nil, err
	}
	seen := make(map[int]bool, len(answer))
	room := p.b.lim.MaxBytes
	for _, i := range answer {
		switch {
		case i < 0 || i >= len(list):
			return nil, refuse(0, "no entry has the chosen index")
		case seen[i]:
			return nil, refuse(0, "an entry is chosen twice")
		case list[i].Encrypted:
			return nil, refuse(0, "the entry is encrypted")
		case !list[i].Regular:
			return nil, refuse(0, "the chosen entry is no regular file")
		}
		if err := p.b.declared(list[i].Size); err != nil {
			return nil, err
		}
		if room -= list[i].Size; room < 0 {
			return nil, p.b.limit(MaxBytes, p.b.lim.MaxBytes)
		}
		seen[i] = true
	}
	return slices.Clone(answer), nil
}

// picked is Pick's answer for files.
func (p *picker) picked(files []File) ([]File, error) {
	if err := p.b.ctxErr(); err != nil {
		return nil, err
	}
	if len(files) == 0 || slices.ContainsFunc(files, func(f File) bool { return f.Err == nil }) {
		return files, nil
	}
	// What ended the call says more than a broken file before it: after a failed source another try can help.
	for _, f := range files {
		if !broken(f.Err) {
			return nil, f.Err
		}
	}
	return nil, files[0].Err
}

// broken reports whether err is about the archive's own content.
func broken(err error) bool {
	f, ok := err.(*failure) //nolint:errorlint // this package's own value
	return ok && f.why == corrupted
}

func (p *picker) zip() ([]File, error) {
	zr, view, err := openZip(p.b, p.src, p.size)
	if err != nil {
		return nil, err
	}
	list := make([]Entry, len(zr.File))
	for i, f := range zr.File {
		mode := f.Mode()
		list[i] = Entry{
			Name: f.Name, Size: declaredSize(f.UncompressedSize64), Packed: declaredSize(f.CompressedSize64),
			Dir: mode.IsDir(), Regular: mode.IsRegular(), Encrypted: f.Flags&zipEncrypted != 0,
		}
	}
	chosen, err := p.chosen(list)
	if err != nil {
		return nil, err
	}
	files := make([]File, len(chosen))
	for k, i := range chosen {
		files[k] = p.zipFile(view, zr.File[i])
		p.b.fault, p.b.in = nil, nil // the next one is judged by itself
	}
	return p.picked(files)
}

func (p *picker) zipFile(view io.ReaderAt, f *zip.File) File {
	if err := method(f, 0); err != nil {
		return File{Err: err}
	}
	r, err := member(p.b, view, f)
	if err != nil {
		return File{Err: err}
	}
	return read(p.b.content(r, false)) // no longer than its size, and all sizes together are under MaxBytes
}

// read is the file that r holds. What came before an error is no file.
func read(r io.Reader) File {
	data, err := io.ReadAll(r)
	if err != nil {
		return File{Err: err}
	}
	return File{Data: data}
}

// declaredSize is a zip's unsigned size as an int64, -1 when it does not fit: a wrapped size would read as small.
func declaredSize(n uint64) int64 {
	if n > math.MaxInt64 {
		return -1
	}
	return int64(n)
}

// rarFrame is more than the reader of a Rar writes for one entry beside its content: headers and names, in both walks.
const rarFrame = 32 << 10

func (p *picker) tar(ctx context.Context, ds decoders) ([]File, error) {
	if p.b.f == Rar {
		// MaxBytes is for the files alone: the headers around them are not the archive's.
		p.b.streamed = -min(min(p.b.lim.MaxEntries, 1<<40)*rarFrame, math.MaxInt64-p.b.lim.MaxBytes)
	}
	list, err := p.tarList(ctx, ds)
	if err != nil {
		return nil, err
	}
	chosen, err := p.chosen(list)
	if err != nil {
		return nil, err
	}
	if len(chosen) == 0 {
		return p.picked(nil)
	}
	got := make(map[int]File, len(chosen))
	for rest := slices.Sorted(slices.Values(chosen)); len(rest) > 0; {
		rest = p.pass(ctx, ds, list, rest, got)
	}
	files := make([]File, len(chosen))
	for k, i := range chosen {
		files[k] = got[i]
	}
	return p.picked(files)
}

// pass reads the entries rest of the list in one way through the archive and puts them into got. A Rar ends at a broken
// file: then pass returns those that another one can read, all that do not build on it.
func (p *picker) pass(ctx context.Context, ds decoders, list []Entry, rest []int, got map[int]File) []int {
	p.b.entries = 0 // each walk counts anew
	t, err := p.open(ctx, ds, seal.Call{What: seal.Chosen, Files: rest})
	if err == nil {
		defer func() { _ = t.Close() }()
	}
	next := 0
	for n, i := range rest {
		if err != nil {
			got[i] = File{Err: err} // the stream has ended, for all that follow
			continue
		}
		skip := i - next
		if next = i + 1; p.b.f == Rar {
			skip = 0 // its reader gives the chosen ones alone
		}
		got[i] = p.tarFile(t, skip, list[i])
		err = got[i].Err
		if broken(err) && p.b.f == Rar {
			return slices.DeleteFunc(slices.Clone(rest[n+1:]), func(j int) bool {
				if list[j].solid {
					got[j] = File{Err: err}
				}
				return list[j].solid
			})
		}
	}
	return nil
}

// tarFile reads the entry behind the next skip ones, which the list has as want.
func (p *picker) tarFile(t *tarStream, skip int, want Entry) File {
	var got Entry
	for range skip + 1 {
		var err error
		if got, err = p.next(t); err != nil {
			return File{Err: changed(err)}
		}
	}
	if got != want {
		return File{Err: errChanged}
	}
	f := read(p.b.content(t.tr, false))
	if f.Err != nil || p.b.f != Rar {
		return f
	}
	// The file's sum is checked behind its last byte, and the reader says then that it was right.
	if hdr, err := t.next(); err != nil || hdr.Typeflag != seal.FlagWhole {
		return File{Err: p.b.project(changed(err))}
	}
	return f
}

func (p *picker) open(ctx context.Context, ds decoders, ask seal.Call) (*tarStream, error) {
	return openTar(ctx, p.b, io.NewSectionReader(p.src, 0, p.size), ds, ask)
}

// tarList walks the whole tar once.
func (p *picker) tarList(ctx context.Context, ds decoders) ([]Entry, error) {
	t, err := p.open(ctx, ds, seal.Call{What: seal.List})
	if err != nil {
		return nil, err
	}
	defer func() { _ = t.Close() }()
	// What a compressed file holds is known only now.
	br := bufio.NewReader(t.stream)
	t.tail.r = br
	head, err := br.Peek(512)
	switch {
	case err != nil && !end(err):
		return nil, err
	case p.b.f != Rar && !tarBlock(head):
		return nil, ErrNotArchive
	}
	var list []Entry
	for {
		e, err := p.next(t)
		if end(err) {
			return list, nil
		}
		if err != nil {
			return nil, err
		}
		if err := p.b.name(p.b.entries, e.Name); err != nil {
			return nil, err
		}
		list = append(list, e)
	}
}

// next is the next entry of t that Pick lists. Every header counts, but a global one describes no file.
func (p *picker) next(t *tarStream) (Entry, error) {
	for {
		hdr, err := t.next()
		if err != nil {
			return Entry{}, err
		}
		if err := p.b.entry(); err != nil {
			return Entry{}, err
		}
		if hdr.Typeflag != tar.TypeXGlobalHeader {
			return p.entry(hdr), nil
		}
	}
}

// entry is hdr as Pick lists it. The reader of a RAR says in records of its own what a tar has no field for.
func (p *picker) entry(hdr *tar.Header) Entry {
	e := Entry{Name: hdr.Name, Size: hdr.Size, Packed: -1}
	switch hdr.Typeflag {
	case tar.TypeDir:
		e.Dir = true
	case tar.TypeReg, tar.TypeGNUSparse:
		e.Regular = true
	}
	if p.b.f != Rar {
		return e
	}
	switch hdr.Typeflag {
	case seal.FlagEncrypted:
		e.Regular, e.Encrypted, e.Size = true, true, -1
	case seal.FlagUnknown:
		e.Size = -1
	}
	e.solid = hdr.PAXRecords[seal.RecordSolid] != ""
	if n, err := strconv.ParseInt(hdr.PAXRecords[seal.RecordSize], 10, 64); err == nil && e.Regular {
		e.Size = n
	}
	if n, err := strconv.ParseInt(hdr.PAXRecords[seal.RecordPacked], 10, 64); err == nil {
		e.Packed = n
	}
	return e
}

var errChanged = refuse(0, "the archive changed while it was read")

// changed is err of the second walk, where the end comes only from a source that is not the one listed.
func changed(err error) error {
	if end(err) {
		return errChanged
	}
	return err
}

// maxNames bounds the names that a call holds in memory.
const maxNames = 64 << 20

// name charges the name of an entry, which the call keeps.
func (b *budget) name(entry int64, name string) error {
	if len(name) > maxName {
		return refuse(entry, "the name is over 4096 bytes")
	}
	if b.names += int64(len(name)); b.names > maxNames {
		return refuse(entry, "the names together are over 64 MiB")
	}
	return nil
}

// method refuses f, the archive's entry'th entry (0 for none), unless it is stored or deflated and not encrypted, what
// member reads. That is the archive's choice, not corruption, so it is refused as itself.
func method(f *zip.File, entry int64) error {
	switch {
	case f.Flags&zipEncrypted != 0:
		return refuse(entry, "the entry is encrypted")
	case f.Method == zip.Store || f.Method == zip.Deflate:
		return nil
	}
	return &failure{why: "the entry uses an unsupported compression method", entry: entry, sentinel: zip.ErrAlgorithm}
}

// zipEncrypted is the general-purpose flag of an encrypted entry.
const zipEncrypted = 0x1
