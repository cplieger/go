package filesafe

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// ReadBoundedInRoot is ReadBounded confined to root's tree (*os.Root): a
// symlink or ".." in name never leads outside it. It is OpenRegularInRoot then
// ReadBoundedFile; take the two apart to keep the descriptor or its FileInfo.
// Only a regular file is read, opened non-blocking so a FIFO with no writer
// cannot stall it. The caller owns root, which is not closed; a nil root is
// ErrUnsafePath, and maxBytes follows ReadBounded's rule.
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
