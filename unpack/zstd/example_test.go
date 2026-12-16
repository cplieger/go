package zstd_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cplieger/go/unpack"
	"github.com/cplieger/go/unpack/zstd"
	kzstd "github.com/klauspost/compress/zstd"
)

// compressed is s as one zstd frame with a window of up to 8 MiB.
func compressed(s string) []byte {
	var b bytes.Buffer
	w, err := kzstd.NewWriter(&b, kzstd.WithWindowSize(8<<20), kzstd.WithSingleSegment(false))
	if err != nil {
		panic(err)
	}
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

func ExampleDecode() {
	rc, err := unpack.Decompress(context.Background(), bytes.NewReader(compressed("hello")), unpack.Zstd, 1<<20,
		unpack.WithDecoder(unpack.Zstd, zstd.Decode))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	fmt.Printf("%s %v\n", data, err)
	// Output: hello <nil>
}

func ExampleDecode_maxDict() {
	big := compressed(strings.Repeat("hello ", 1<<20)) // 6 MiB of content keeps the window above 1 MiB
	rc, err := zstd.Decode(context.Background(), bytes.NewReader(big), 1<<20)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer rc.Close()
	_, err = io.ReadAll(rc)
	if le, ok := errors.AsType[*unpack.LimitError](err); ok {
		fmt.Println(le.Limit, le.At)
	}
	// Output: max_dict 1048576
}
