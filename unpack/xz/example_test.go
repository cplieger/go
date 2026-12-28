package xz_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/cplieger/go/unpack"
	"github.com/cplieger/go/unpack/xz"
)

func ExampleDecoder() {
	src, err := os.Open("testdata/sample-crc64.srt.xz")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer src.Close()

	rc, err := unpack.Decompress(context.Background(), src, unpack.Xz, 32<<20, 32<<20, xz.Decoder())
	if err != nil {
		fmt.Println(err)
		return
	}
	defer rc.Close()
	lines := bufio.NewScanner(rc)
	for range 3 {
		lines.Scan()
		fmt.Println(lines.Text())
	}
	// Output:
	// 1
	// 00:00:02,000 --> 00:00:03,500
	// Line 1: the lighthouse keeper counts 7 gulls.
}

func ExampleDecoder_maxDict() {
	src, err := os.Open("testdata/sample-dict24.srt.xz") // compressed with a 24 MiB dictionary
	if err != nil {
		fmt.Println(err)
		return
	}
	defer src.Close()

	rc, err := unpack.Decompress(context.Background(), src, unpack.Xz, 16<<20, 16<<20, xz.Decoder())
	if err != nil {
		fmt.Println(err)
		return
	}
	defer rc.Close()
	_, err = io.ReadAll(rc)
	if le, ok := errors.AsType[*unpack.LimitError](err); ok {
		fmt.Println(le.Limit, le.At)
	}
	// Output: max_dict 16777216
}
