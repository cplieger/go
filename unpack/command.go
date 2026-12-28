package unpack

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/cplieger/go/unpack/internal/process"
	"github.com/cplieger/go/unpack/internal/seal"
)

// Command reads f, [Xz] or [Zstd] and so TarXz or TarZstd too, with the system's own program at path, for an app that
// links no decoder. path is absolute. The program runs without a shell, as path -dc, and its environment is env and the
// variables that carry the memory limit, nothing of the app's own.
//
// The dictionary limit of the call becomes the program's: XZ_DEFAULTS for xz, --memory for zstd. A program that stops
// at it reads as a corrupt stream, since only the program knows why it stopped. A program can pass its limit by, as the
// xz of BusyBox does, and zstd for a part in the format of xz, so the system also gives it no more memory than the
// dictionary limit and 64 MiB.
//
// A call that ends early, or whose context does, kills the program and whatever it started. A non-zero exit, or an end
// before the program has read all of its input, is a corrupt stream, and a program that cannot be started, 127 included,
// or that somebody else ends is [ErrProgram]. What it writes to its standard error is dropped.
func Command(f Format, path string, env []string) Option { return command(f, path, env, programMemory) }

// programMemory is what a program may take beside the dictionary: its buffers, and in zstd the stacks of its threads.
const programMemory = 64 << 20

// maxZstdDict is the largest value that zstd takes for its limit. It ends with an error for a larger one.
const maxZstdDict = 1 << 31

func command(f Format, path string, env []string, beside uint64) Option {
	env = slices.Clone(env)
	start := func(ctx context.Context, r io.Reader, c seal.Call, args, env []string) (io.ReadCloser, error) {
		bounds := process.Bounds{Memory: uint64(c.MaxDict) + beside}
		return process.Start(ctx, process.Program{Path: path, Args: append([]string{path, "-dc"}, args...), Env: env, Bounds: bounds}, r)
	}
	switch {
	case !filepath.IsAbs(path):
		return seal.Invalid(errors.New("unpack: Command needs an absolute path"))
	case f == Xz:
		return seal.New(seal.Xz, func(ctx context.Context, r io.Reader, c seal.Call) (io.ReadCloser, error) {
			// XZ_OPT is read after XZ_DEFAULTS and could lift the limit again.
			limit := "XZ_DEFAULTS=--threads=1 --memlimit-decompress=" + strconv.FormatUint(uint64(c.MaxDict)+xzOverhead, 10)
			return start(ctx, r, c, nil, append(slices.Clone(env), limit, "XZ_OPT="))
		})
	case f == Zstd:
		return seal.New(seal.Zstd, func(ctx context.Context, r io.Reader, c seal.Call) (io.ReadCloser, error) {
			return start(ctx, r, c, []string{"--memory=" + strconv.FormatUint(min(uint64(c.MaxDict), maxZstdDict), 10)}, env)
		})
	}
	return seal.Invalid(errors.New("unpack: Command takes Xz or Zstd"))
}

// xzOverhead is what xz needs beside the dictionary: its tables and buffers, under 1 MiB in one thread.
const xzOverhead = 4 << 20
