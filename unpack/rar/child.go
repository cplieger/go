package rar

import (
	"archive/tar"
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/cplieger/go/unpack/internal/seal"
	"github.com/nwaples/rardecode/v2"
)

// child reads a RAR from in, behind the line that says what of it, and writes its entries to out as a tar. Its result is
// the exit code.
func child(in io.Reader, out io.Writer) int {
	br := bufio.NewReader(in)
	line, err := br.ReadBytes('\n')
	var c seal.Call
	if err != nil || json.Unmarshal(line, &c) != nil {
		return 2
	}
	debug.SetMemoryLimit(int64(memory(c) / 4 * 3)) //nolint:gosec // under 16 GiB; collect before the system refuses
	err = convert(br, out, c)
	if err == nil {
		_, err = io.Copy(io.Discard, br) // what follows the archive; the parent feeds all of its input
	}
	return exit(err)
}

// exit is the exit code for err.
func exit(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, rardecode.ErrDictionaryTooLarge):
		return exits[seal.ErrDict]
	case errors.Is(err, rardecode.ErrArchiveEncrypted):
		return exits[seal.ErrEncrypted]
	case errors.Is(err, rardecode.ErrMultiVolume), errors.Is(err, rardecode.ErrBadVolumeNumber):
		return exits[seal.ErrVolumes]
	}
	return 1
}

// convert writes the entries that c asks for, and stops behind the last chosen one: what follows cannot take its time.
func convert(in io.Reader, out io.Writer, c seal.Call) error {
	r, err := rardecode.NewReader(&source{r: in}, rardecode.MaxDictionarySize(int64(c.MaxDict)))
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(out, 64<<10)
	tw := tar.NewWriter(w)
	for i := 0; c.What != seal.Chosen || len(c.Files) > 0; i++ {
		h, err := next(r, i)
		if err == io.EOF { //nolint:errorlint // source and rardecode answer the sentinel itself for a clean end
			break
		}
		switch {
		case err != nil:
		case c.What != seal.Chosen:
			err = entry(tw, r, h, c.What == seal.List)
		case i == c.Files[0]:
			c.Files = c.Files[1:]
			err = errors.Join(chosen(tw, r, h), w.Flush())
		}
		if err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), w.Flush())
}

// chosen writes h with its content, and behind it whether that was whole. A broken file is filled up with zeros, so that
// another can follow it.
func chosen(tw *tar.Writer, r *rardecode.Reader, h *rardecode.FileHeader) error {
	verdict := &tar.Header{Typeflag: seal.FlagWhole, Format: tar.FormatPAX}
	if err := entry(tw, r, h, false); err != nil {
		if exit(err) != 1 {
			return err
		}
		verdict.Typeflag = seal.FlagBroken
		if _, err := io.Copy(tw, zeros{}); err != tar.ErrWriteTooLong { //nolint:errorlint // the sentinel itself: the entry is full
			return err
		}
	}
	return tw.WriteHeader(verdict)
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// next is entry i, the one after those that were read.
func next(r *rardecode.Reader, i int) (*rardecode.FileHeader, error) {
	h, err := r.Next()
	if i == 0 && err == rardecode.ErrInvalidFileBlock { //nolint:errorlint // rardecode answers the sentinel itself
		return nil, rardecode.ErrBadVolumeNumber // the first file began in another part, which only RAR 5 numbers
	}
	return h, err
}

var errSize = errors.New("rar: a size cannot be")

// entry writes h, with its content unless the call asks for the list alone.
func entry(tw *tar.Writer, r *rardecode.Reader, h *rardecode.FileHeader, list bool) error {
	if h.PackedSize < 0 || h.UnPackedSize < 0 && !h.UnKnownSize {
		return errSize
	}
	flag, link, err := kind(r, h)
	if err != nil {
		return err
	}
	th := &tar.Header{
		Typeflag: flag, Name: h.Name, Linkname: link, Mode: int64(h.Mode().Perm()), ModTime: h.ModificationTime,
		Format: tar.FormatPAX, PAXRecords: map[string]string{seal.RecordPacked: strconv.FormatInt(h.PackedSize, 10)},
	}
	if th.ModTime.IsZero() {
		th.ModTime = time.Now()
	}
	content := flag == tar.TypeReg && !list
	switch {
	case content:
		th.Size = h.UnPackedSize
	case list && (flag == tar.TypeReg || flag == seal.FlagEncrypted && !h.UnKnownSize):
		th.PAXRecords[seal.RecordSize] = strconv.FormatInt(h.UnPackedSize, 10)
	}
	if err = tw.WriteHeader(th); err != nil || !content {
		return err
	}
	_, err = io.Copy(tw, r) // rardecode checks the file's sum at its end
	return err
}

// kind is the tar type of h and, for a link, its target.
func kind(r io.Reader, h *rardecode.FileHeader) (flag byte, target string, err error) {
	switch {
	case h.Encrypted:
		return seal.FlagEncrypted, "", nil
	case h.LinkType == rardecode.LinkTypeHardLink:
		return tar.TypeLink, h.LinkTarget, nil
	case h.LinkType == rardecode.LinkTypeUnixSymlink:
		return tar.TypeSymlink, h.LinkTarget, nil
	case h.LinkType != 0, h.UnKnownSize:
		return seal.FlagUnknown, "", nil
	case h.IsDir:
		return tar.TypeDir, "", nil
	case h.Mode()&fs.ModeSymlink != 0: // before RAR 5 a link's target is its content
		b, err := io.ReadAll(io.LimitReader(r, maxTarget+1))
		return tar.TypeSymlink, string(b), err
	}
	return tar.TypeReg, "", nil
}

// maxTarget bounds a link's target. unpack refuses a longer one.
const maxTarget = 4096
