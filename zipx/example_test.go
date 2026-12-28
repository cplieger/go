package zipx_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"

	"github.com/cplieger/go/zipx"
)

func ExampleNewReader() {
	upload := []byte("this is no archive")
	r, err := zipx.NewReader(bytes.NewReader(upload), int64(len(upload)), 1000)
	switch {
	case errors.Is(err, zip.ErrFormat):
		fmt.Println("not a ZIP file")
	case err != nil: // zipx.ErrTooMany, zipx.ErrDamaged or an error of the file
		fmt.Println("refused:", err)
	default:
		fmt.Println(len(r.File), "entries")
	}
	// Output: not a ZIP file
}
