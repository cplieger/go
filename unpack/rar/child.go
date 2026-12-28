package rar

import (
	"archive/tar"
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"syscall"
	"time"

	"github.com/cplieger/go/unpack/internal/seal"
	"github.com/nwaples/rardecode/v2"
)

// child reads a RAR from in and writes its entries to out as a tar. Its result is the exit code.
func child(in io.Reader, out io.Writer, args []string) int {
	c, err := call(args)
	if err != nil {
		return 2
	}
	expired := make(chan os.Signal, 1)
	signal.Notify(expired, syscall.SIGXCPU)
	go func() {
		<-expired
		os.Exit(exits[seal.ErrTime])
	}()
	debug.SetMemoryLimit(int64(memory(c) / 4 * 3)) //nolint:gosec // under 16 GiB; collect before the system refuses
	err = convert(in, out, c)
	if err == nil {
		_, err = io.Copy(io.Discard, in) // what follows the archive; the parent feeds all of its input
	}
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

func call(args []string) (c seal.Call, err error) {
	if len(args) != 2 {
		return c, errArgs
	}
	only, err1 := strconv.Atoi(args[0])
	dict, err2 := strconv.ParseUint(args[1], 10, 32)
	return seal.Call{Only: only, MaxDict: uint32(dict)}, errors.Join(err1, err2)
}

var errArgs = errors.New("rar: the child takes two arguments")

// convert writes the entries c asks for. An index below 0 or past the end asks for none, which the parent refuses.
func convert(in io.Reader, out io.Writer, c seal.Call) error {
	r, err := rardecode.NewReader(&source{r: in}, rardecode.MaxDictionarySize(int64(c.MaxDict)))
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(out, 64<<10)
	tw := tar.NewWriter(w)
	for i := 0; ; i++ {
		h, err := next(r, i)
		if err == io.EOF { //nolint:errorlint // source and rardecode answer the sentinel itself for a clean end
			break
		}
		if err != nil {
			return err
		}
		if c.Only >= 0 && i != c.Only {
			continue
		}
		if err := entry(tw, r, h, c.Only == seal.List); err != nil {
			return err
		}
		if i == c.Only {
			break // what stands behind it cannot take its time or spoil it
		}
	}
	return errors.Join(tw.Close(), w.Flush())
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
