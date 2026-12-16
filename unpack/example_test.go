package unpack_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cplieger/go/unpack"
	"github.com/cplieger/go/unpack/xz"
)

func gzipOf(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

func ExampleDecompress() {
	rc, err := unpack.Decompress(context.Background(), bytes.NewReader(gzipOf("hello")), unpack.Gz, 1<<20)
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
		rc, err := unpack.Decompress(context.Background(), bytes.NewReader(src), unpack.Gz, 500)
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
	// corrupt: unpack: corrupt or unreadable gz stream
}

// ExampleWithDecoder reads an xz-compressed file of at most 64 MiB with the xz subpackage's decoder.
func ExampleWithDecoder() {
	src, err := os.Open("tool_linux_amd64.xz")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer src.Close()
	rc, err := unpack.Decompress(context.Background(), src, unpack.Xz, 64<<20, unpack.WithDecoder(unpack.Xz, xz.Decode))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer rc.Close()
	if _, err := io.Copy(io.Discard, rc); err != nil {
		fmt.Println(err)
	}
}
