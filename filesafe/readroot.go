package filesafe

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// ReadBoundedInRoot reads the regular file name inside root, at most maxBytes,
// as ReadBounded does: a symlink or ".." in name never leads outside root, and
// the open does not block on a FIFO. A caller that needs the descriptor or its
// FileInfo opens with OpenRegularInRoot and reads with ReadBoundedFile. It
// judges no owner: read a key or credential file as docs/file-modes.md says
// under "Key material and data". The caller owns and closes root; a nil root
// is ErrUnsafePath.
func ReadBoundedInRoot(ctx context.Context, root *os.Root, name string, maxBytes int64) ([]byte, error) {
	if root == nil {
		return nil, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	if capErr := checkReadCap(maxBytes); capErr != nil {
		return nil, capErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("filesafe: %w", ctxErr)
	}
	f, _, err := OpenRegularInRoot(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// f's name joins root.Name() and name, which this package derived.
	return readBoundedFile(ctx, f, maxBytes, filepath.Clean(name), derivedErr)
}
