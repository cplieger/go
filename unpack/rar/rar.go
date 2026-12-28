package rar

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync/atomic"

	"github.com/cplieger/go/unpack"
	"github.com/cplieger/go/unpack/internal/process"
	"github.com/cplieger/go/unpack/internal/seal"
)

// Reader reads [unpack.Rar], RAR 5 and the older form, solid archives included, but no file that RAR 1.5 itself packed. A
// call without [Child] in the app's main is refused. An archive in several files and one whose list is encrypted are refused; so is an
// encrypted file, once it is chosen or unpacked.
func Reader() unpack.Option { return seal.New(seal.Rar, start) }

// Child is the reading half. Call it as the first thing in main, before the app reads its flags or opens a file: in the
// app it returns at once, and in the child that [Reader] starts it reads the RAR and ends the program. A test that
// reads RAR calls it at the start of TestMain.
func Child() {
	if len(os.Args) > 0 && os.Args[0] == childName {
		os.Exit(child(os.Stdin, os.Stdout))
	}
	called.Store(true)
}

// called says that this program's main calls Child. Without it a child would run the whole app.
var called atomic.Bool

// childName is the child's own name, os.Args[0], which no installed program has. What the call asks for is the first line
// of its input, since a list of files can be longer than an argument may be.
const childName = "unpack rar child"

func start(ctx context.Context, r io.Reader, c seal.Call) (io.ReadCloser, error) {
	if !called.Load() {
		return nil, seal.ErrNoChild
	}
	ask, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	// Reading is one thread's work. In an app with cgo each thread takes 8 MiB, so one for each core could fill the bound.
	env := []string{"GOMAXPROCS=2"}
	b := bounds(c)
	if used := uint64(c.Used.Seconds()); used < b.Seconds {
		b.Seconds -= used
	} else {
		return nil, seal.ErrTime
	}
	child := process.Program{Path: "/proc/self/exe", Args: []string{childName}, Env: env, Used: c.Used, Bounds: b, Go: true}
	p, err := process.Start(ctx, child, io.MultiReader(bytes.NewReader(append(ask, '\n')), r))
	if err != nil {
		return nil, err
	}
	return parent{p}, nil
}

// What the child may take, beside what the call's limits ask for. A second reads several MiB of the slowest archives,
// and rardecode holds the dictionary twice while it grows.
const (
	baseSeconds    = 10
	bytesPerSecond = 4 << 20
	baseMemory     = 256 << 20
	dictCopies     = 3
)

func memory(c seal.Call) uint64 { return baseMemory + dictCopies*uint64(c.MaxDict) }

func bounds(c seal.Call) process.Bounds {
	b := process.Bounds{Seconds: baseSeconds + uint64(c.MaxBytes/bytesPerSecond), Memory: memory(c)} //nolint:gosec // MaxBytes is positive
	if process.Raced {
		b.Memory = 0
	}
	return b
}

// parent turns the child's exit into the reason it stands for.
type parent struct{ io.ReadCloser }

func (p parent) Read(b []byte) (int, error) {
	n, err := p.ReadCloser.Read(b)
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		for reason, code := range exits {
			if exit.ExitCode() == code {
				return n, reason
			}
		}
	}
	return n, err
}

// exits are the child's exit codes for what a caller can tell apart. 1 is a corrupt archive, and so is 2, with which Go's
// runtime ends the child at a fault or when it needs more memory than it may have.
var exits = map[error]int{seal.ErrDict: 3, seal.ErrEncrypted: 4, seal.ErrVolumes: 5}
