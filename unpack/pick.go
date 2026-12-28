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
}

// Pick returns the content of one file of the archive in src, size bytes long. It calls choose once with every entry
// in archive order, and reads the entry at the index that choose returns; an error of choose is Pick's own answer.
//
// The format is known by the first bytes: every tar format, Zip and Rar, these two also behind something else as in a
// self-extracting archive. Input that is none of them is [ErrNotArchive], also a compressed file that holds no tar, and
// a tar without an entry, which is nothing but zeros. A tar is walked twice, once for the list and once up to the
// chosen entry, and both walks count against MaxBytes. Of a Zip only the chosen entry counts. A Rar is read twice too,
// and there the chosen entry counts and about 1.5 KiB for each entry of the list. MaxEntryBytes bounds the chosen entry
// alone, so a large file beside it does no harm. A name over 4096 bytes is refused, and all names together stay under
// 64 MiB.
//
// The content is whole and has the archive's own checksum where a Zip or a Rar gives one, but for the BLAKE2 one of a
// Rar, which is not checked. Of the rest of the archive Pick promises nothing. src must not change during the call.
func Pick(ctx context.Context, src io.ReaderAt, size int64, l Limits, choose func([]Entry) (int, error), opts ...Option) ([]byte, error) {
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
	content, err := p.zip()
	if sure || !errors.Is(err, errNoContainer) {
		return content, err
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
	choose func([]Entry) (int, error)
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

// chosen asks for the entry to read and checks the answer.
func (p *picker) chosen(list []Entry) (int, error) {
	i, err := p.choose(list)
	switch {
	case err != nil:
		return 0, err
	case i < 0 || i >= len(list):
		return 0, refuse(0, "no entry has the chosen index")
	case list[i].Encrypted:
		return 0, refuse(0, "the entry is encrypted")
	case !list[i].Regular:
		return 0, refuse(0, "the chosen entry is no regular file")
	}
	return i, p.b.declared(list[i].Size)
}

func (p *picker) zip() ([]byte, error) {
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
	i, err := p.chosen(list)
	if err == nil {
		err = method(zr.File[i], 0)
	}
	if err != nil {
		return nil, err
	}
	r, err := member(p.b, view, zr.File[i])
	if err != nil {
		return nil, err
	}
	content, err := io.ReadAll(p.b.content(p.b.stream(r), false))
	if err != nil {
		return nil, err // what was read so far is no file
	}
	return content, nil
}

// declaredSize is a zip's unsigned size as an int64, -1 when it does not fit: a wrapped size would read as small.
func declaredSize(n uint64) int64 {
	if n > math.MaxInt64 {
		return -1
	}
	return int64(n)
}

func (p *picker) tar(ctx context.Context, ds decoders) ([]byte, error) {
	list, err := p.tarList(ctx, ds)
	if err != nil {
		return nil, err
	}
	i, err := p.chosen(list)
	if err != nil {
		return nil, err
	}
	p.b.entries = 0 // the second walk counts anew
	// The reader of a RAR gives the chosen entry alone, as the first one.
	only, before := seal.All, i
	if p.b.f == Rar {
		only, before = i, 0
	}
	t, err := p.open(ctx, ds, only)
	if err != nil {
		return nil, err
	}
	defer func() { _ = t.Close() }()
	var got Entry
	for range before + 1 {
		if got, err = p.next(t); err != nil {
			return nil, changed(err)
		}
	}
	if got != list[i] {
		return nil, errChanged
	}
	content, err := io.ReadAll(p.b.content(t.tr, false))
	if err == nil && p.b.f == Rar {
		// The file's sum is checked behind its last byte, and the reader says so at its own end.
		if _, err = t.next(); end(err) {
			err = nil
		}
	}
	if err != nil {
		return nil, err
	}
	return content, nil
}

func (p *picker) open(ctx context.Context, ds decoders, only int) (*tarStream, error) {
	return openTar(ctx, p.b, io.NewSectionReader(p.src, 0, p.size), ds, only)
}

// tarList walks the whole tar once.
func (p *picker) tarList(ctx context.Context, ds decoders) ([]Entry, error) {
	t, err := p.open(ctx, ds, seal.List)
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
		if err := p.b.name(e.Name); err != nil {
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

// maxNames bounds the names that Pick holds in memory.
const maxNames = 64 << 20

// name charges one listed name.
func (b *budget) name(name string) error {
	if len(name) > maxName {
		return refuse(b.entries, "the name is over 4096 bytes")
	}
	if b.names += int64(len(name)); b.names > maxNames {
		return refuse(b.entries, "the names together are over 64 MiB")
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
