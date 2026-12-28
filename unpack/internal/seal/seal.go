// Package seal holds what unpack and its format packages hand to each other. Nobody outside this module can import it,
// so a decoder is always one that this module wrote.
package seal

import (
	"context"
	"errors"
	"io"
	"syscall"
	"time"
)

// Kind is the compression or the archive an [Option] reads.
type Kind uint8

// The kinds.
const (
	Xz Kind = iota + 1
	Zstd
	Rar
)

// Call is what a call asks of a decoder.
type Call struct {
	Used     *time.Duration `json:"-"` // of the processor, by the decoders of this call before; a Rar adds its own
	Files    []int          // for Chosen: the entries' indexes, in the archive's order
	MaxBytes int64          // what may come out
	MaxDict  uint32         // the bytes of dictionary it may hold
	What     What           // for Rar alone
}

// What says which entries of an archive a decoder gives.
type What uint8

// The answers. Behind each chosen entry that was whole comes one of the type FlagWhole. A broken one ends the stream.
const (
	All    What = iota // each with its content
	List               // each without
	Chosen             // the ones of Files with their content
)

// Decode opens the stream r and reads it up to its io.EOF. A stream that needs a larger dictionary than the call allows
// fails with [ErrDict] itself. For an archive it gives a tar of the entries the call asks for. One goroutine reads and
// closes the result, and both return once ctx is done and r returns.
type Decode func(ctx context.Context, r io.Reader, c Call) (io.ReadCloser, error)

var (
	// ErrDict is a stream whose dictionary is above the limit.
	ErrDict = errors.New("the dictionary is above the limit")
	// ErrEncrypted is an archive whose list is encrypted.
	ErrEncrypted = errors.New("the archive is encrypted")
	// ErrVolumes is an archive that goes on in another file.
	ErrVolumes = errors.New("the archive goes on in another file")
	// ErrTime is an archive that takes more time than the call allows.
	ErrTime = errors.New("the archive takes too much time")
	// ErrNoChild is an app that has not called rar.Child.
	ErrNoChild = errors.New("rar.Child is not called")
)

// ProgramError is a program that says nothing about its input: it could not be started, or it was ended from outside.
type ProgramError struct {
	Errno syscall.Errno // why it could not be started, 0 where the system gave no reason
	Ended bool          // it was started
}

func (ProgramError) Error() string { return "the program did not run to its end" }

// NotStarted is the [ProgramError] for err, of which it keeps the system's reason alone.
func NotStarted(err error) error {
	errno, _ := errors.AsType[syscall.Errno](err)
	return ProgramError{Errno: errno}
}

// The type flags of a tar that stand for entries of a RAR which nobody can read, and the PAX records that carry what a
// tar has no field for.
const (
	FlagEncrypted = 'E'
	FlagUnknown   = 'U' // an entry without a size, or of a kind that is not unpacked
	FlagWhole     = 'W'
	RecordSize    = "CPLIEGER.unpack.size"
	RecordPacked  = "CPLIEGER.unpack.packed"
	RecordSolid   = "CPLIEGER.unpack.solid" // there when the entry builds on those before it
)

// Option brings one format to a call.
type Option struct {
	decode Decode
	err    error
	kind   Kind
}

// New is the Option that reads k with d.
func New(k Kind, d Decode) Option { return Option{kind: k, decode: d} }

// Invalid is an Option that a caller built wrongly; the call that gets it answers err.
func Invalid(err error) Option { return Option{err: err} }

// Open returns what o holds. The zero Option holds nothing.
func Open(o Option) (Kind, Decode, error) { return o.kind, o.decode, o.err }
