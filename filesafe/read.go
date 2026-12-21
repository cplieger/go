package filesafe

import (
	"context"
	"fmt"
	"io"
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

// ReadBounded reads at most maxBytes from path, or ErrFileTooLarge, also for
// a file that grows past it during the read; ctx is checked before the open
// and before the read. Only a regular file is read (else ErrNotRegular),
// opened non-blocking so a FIFO with no writer cannot stall it. Unlike the
// writes it follows symlinks: read where a less-trusted principal can write
// with ReadBoundedInRoot. On Windows its handle does not block a filesafe
// write. maxBytes 0 admits only an empty file; a negative one is
// ErrInvalidArgument: a read bound is never "no cap", as WithMaxBytes can be.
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

// ReadBoundedFile is ReadBounded for a file the caller opened itself, for
// example through an *os.Root to confine the path: it reads at most maxBytes
// from f and returns ErrFileTooLarge if the file exceeds maxBytes, including
// if it grows past the limit during the read. ctx is checked before the size
// stat and before the read. The caller owns f; ReadBoundedFile does not close
// it. A nil f returns ErrUnsafePath, and maxBytes follows ReadBounded's rule.
func ReadBoundedFile(ctx context.Context, f *os.File, maxBytes int64) ([]byte, error) {
	if f == nil {
		return nil, fmt.Errorf("%w: nil file", ErrUnsafePath)
	}
	return readBoundedFile(ctx, f, maxBytes, filepath.Clean(f.Name()), nameOSErr)
}

// readBoundedFile is ReadBoundedFile's steps on f, naming a failure name: wrap
// is nameOSErr for the caller's own file and derivedErr for one this package
// opened, whose name it derived.
func readBoundedFile(ctx context.Context, f *os.File, maxBytes int64, name string, wrap func(name, detail string, err error) error) ([]byte, error) {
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
		return nil, fmt.Errorf("%w; the file grew during the read", &FileTooLargeError{Size: int64(len(data)), Limit: maxBytes})
	}
	return data, nil
}
