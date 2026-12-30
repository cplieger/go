package filesafe

import (
	"os"
	"syscall"
)

// readFlags opens a name that can hold anything: a FIFO does not block, and a
// terminal does not become the controlling one of a session leader without any
// (open(2), O_NOCTTY), which would send that process the terminal's signals.
const readFlags = os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOCTTY

// openRead opens clean read-only, following symlinks. O_NONBLOCK makes an
// open on a FIFO with no writer return at once, so the caller's regular-file
// check refuses it rather than the open hanging; it changes nothing for a
// regular file's reads.
func openRead(clean string) (*os.File, error) {
	f, err := os.OpenFile(clean, readFlags, 0)
	if err != nil {
		return nil, socketRefusal(err, clean, func() (os.FileInfo, error) { return os.Stat(clean) })
	}
	return f, nil
}
