package filesafe

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
)

// saturateAdd returns a + b clamped to math.MaxInt64 on overflow.
func saturateAdd(a, b int64) int64 {
	sum := a + b
	if sum < a {
		return math.MaxInt64
	}
	return sum
}

// ReadBounded reads the regular file at the absolute path, at most maxBytes:
// a larger file, one that grows past the cap included, is ErrFileTooLarge; 0
// admits only an empty file and a negative cap is ErrInvalidArgument. ctx is
// checked before the open and the read. The open does not block on a FIFO,
// and a non-regular file is ErrNotRegular. It follows symlinks
// (ReadBoundedInRoot confines the lookup) and judges no owner: read a key or
// credential file with ReadPrivate.
func ReadBounded(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	cleanPath, err := validateAbsClean(path)
	if err != nil {
		return nil, err
	}
	if capErr := checkReadCap(maxBytes); capErr != nil {
		return nil, capErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("filesafe: %w", ctxErr)
	}
	f, err := openRead(cleanPath)
	if err != nil {
		return nil, nameOSErr(cleanPath, "open the file", err)
	}
	defer f.Close()
	if _, statErr := statRegular(f, cleanPath); statErr != nil {
		return nil, nameOSErr(cleanPath, "stat the open file", statErr)
	}
	return ReadBoundedFile(ctx, f, maxBytes)
}

// checkReadCap refuses a negative read bound before anything is opened.
func checkReadCap(maxBytes int64) error {
	if maxBytes < 0 {
		return fmt.Errorf("%w: maxBytes %d is negative", ErrInvalidArgument, maxBytes)
	}
	return nil
}

// ReadBoundedFile is ReadBounded for a file the caller opened itself, an
// *os.File or one of any fs.FS, and closes itself. A file over maxBytes is
// ErrFileTooLarge, with FileTooLargeError.Grew where only the read showed it.
// The kind of file is not judged. ctx is checked before the size stat and
// before the read. A nil f returns ErrUnsafePath. FailedName gives f's own
// Name, and none for a file without that method.
func ReadBoundedFile(ctx context.Context, f fs.File, maxBytes int64) ([]byte, error) {
	if osFile, ok := f.(*os.File); f == nil || ok && osFile == nil {
		return nil, fmt.Errorf("%w: nil file", ErrUnsafePath)
	}
	named, ok := f.(interface{ Name() string })
	if !ok {
		return readBoundedFile(ctx, f, maxBytes, "", derivedErr) // its error can hold a path the caller never saw
	}
	return readBoundedFile(ctx, f, maxBytes, filepath.Clean(named.Name()), nameOSErr)
}

// readBoundedFile is ReadBoundedFile's steps on f, naming a failure name: wrap
// is nameOSErr for the caller's own file and derivedErr for one this package
// opened, whose name it derived.
func readBoundedFile(ctx context.Context, f fs.File, maxBytes int64, name string, wrap func(name, detail string, err error) error) ([]byte, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("filesafe: %w", ctxErr)
	}
	if capErr := checkReadCap(maxBytes); capErr != nil {
		return nil, capErr
	}
	fi, err := f.Stat()
	if err != nil {
		return nil, wrap(name, "stat the open file", err)
	}
	if fi.Size() > maxBytes {
		return nil, &FileTooLargeError{Size: fi.Size(), Limit: maxBytes}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("filesafe: %w", ctxErr)
	}
	data, err := io.ReadAll(io.LimitReader(f, saturateAdd(maxBytes, 1)))
	if err != nil {
		return nil, wrap(name, "read the open file", err)
	}
	if int64(len(data)) > maxBytes {
		now, statErr := f.Stat() // a file of /proc or a pipe tells no size, and did not grow
		return nil, &FileTooLargeError{Size: int64(len(data)), Limit: maxBytes, Grew: statErr == nil && now.Size() > maxBytes}
	}
	return data, nil
}
