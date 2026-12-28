package unpack_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cplieger/go/unpack"
)

// limits are sized for an installer that unpacks release assets.
var limits = unpack.Limits{MaxBytes: 3 << 30, MaxEntries: 20_000, MaxEntryBytes: 3 << 30, MaxDict: 64 << 20}

// tarOf builds a tar holding one executable file per name.
func tarOf(names ...string) []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, name := range names {
		_ = w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: 5, Typeflag: tar.TypeReg})
		_, _ = w.Write([]byte("hello"))
	}
	_ = w.Close()
	return b.Bytes()
}

func gzipOf(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

func ExampleExtract() {
	dir, err := os.MkdirTemp("", "unpack-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer os.RemoveAll(dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer root.Close()

	name, f := unpack.FormatOf("tool_linux_amd64.tar")
	report, err := unpack.Extract(context.Background(), root, bytes.NewReader(tarOf("bin/tool")), f, limits)
	if err != nil {
		fmt.Println(err)
		return
	}
	fi, err := root.Stat("bin/tool")
	if err != nil {
		fmt.Println(err)
		return
	}
	// The created bin directory counts as an entry.
	fmt.Println(name, report.Entries, report.Bytes, fi.Mode())
	// Output: tool_linux_amd64 2 5 -rwxr-xr-x
}

func ExampleExtract_refused() {
	dir, err := os.MkdirTemp("", "unpack-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer os.RemoveAll(dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer root.Close()

	_, err = unpack.Extract(context.Background(), root, bytes.NewReader(tarOf("ok", "../escape")), unpack.Tar, limits)
	fmt.Println(err)
	// Output: unpack: entry 2: the name leaves the destination
}

func ExampleDecompress() {
	rc, err := unpack.Decompress(context.Background(), bytes.NewReader(gzipOf("hello")), unpack.Gz, 1<<20, 1<<20)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	fmt.Printf("%s %v\n", data, err)
	// Output: hello <nil>
}

func ExampleLimitError() {
	large := gzipOf(strings.Repeat("a", 1000))
	small := gzipOf(strings.Repeat("a", 100))
	truncated := small[:len(small)-4]
	for _, src := range [][]byte{large, truncated} {
		rc, err := unpack.Decompress(context.Background(), bytes.NewReader(src), unpack.Gz, 500, 1<<20)
		if err != nil {
			fmt.Println(err)
			return
		}
		_, err = io.ReadAll(rc)
		_ = rc.Close()
		if le, ok := errors.AsType[*unpack.LimitError](err); ok {
			fmt.Println("over the limit:", le.Limit, le.At)
			continue
		}
		fmt.Println("corrupt:", err)
	}
	// Output:
	// over the limit: max_bytes 500
	// corrupt: unpack: corrupt gz stream
}

func ExamplePick() {
	var b bytes.Buffer
	b.WriteString("#!/bin/sh\nexit 0\n") // a self-extracting archive's stub
	w := zip.NewWriter(&b)
	for _, name := range []string{"movie.en.srt", "readme.txt", "movie.fr.srt"} {
		f, _ := w.Create(name)
		_, _ = f.Write([]byte("content of " + name))
	}
	_ = w.Close()

	files, err := unpack.Pick(context.Background(), bytes.NewReader(b.Bytes()), int64(b.Len()), limits, func(entries []unpack.Entry) (chosen []int, err error) {
		for i, e := range entries {
			if e.Regular && strings.HasSuffix(e.Name, ".srt") {
				chosen = append(chosen, i)
			}
		}
		return chosen, nil
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, f := range files {
		fmt.Printf("%s %v\n", f.Data, f.Err)
	}
	// Output:
	// content of movie.en.srt <nil>
	// content of movie.fr.srt <nil>
}

func ExamplePick_notArchive() {
	src := strings.NewReader("1\n00:00:01,000 --> 00:00:02,000\nhello\n")
	_, err := unpack.Pick(context.Background(), src, src.Size(), limits, func([]unpack.Entry) ([]int, error) { return []int{0}, nil })
	fmt.Println(errors.Is(err, unpack.ErrNotArchive))
	// Output: true
}

// This extracts a tar.xz release asset with the system's own xz. An app that would rather read it in the process
// passes xz.Decoder() of the xz package instead.
func ExampleCommand() {
	dir, err := os.MkdirTemp("", "unpack-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer os.RemoveAll(dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer root.Close()
	src, err := os.Open("tool_linux_amd64.tar.xz")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer src.Close()

	_, err = unpack.Extract(context.Background(), root, src, unpack.TarXz, limits, unpack.Command(unpack.Xz, "/usr/bin/xz", nil))
	if err != nil {
		fmt.Println(err)
	}
}
