// Package xmlx reads XML from another program, such as a feed, with a limit
// on what it can cost.
package xmlx

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
)

var (
	// ErrTooMany is a document with more elements and attributes than allowed.
	ErrTooMany = errors.New("xmlx: the document has too many elements")
	// ErrDirective is a document with a DOCTYPE or another directive, which
	// no feed needs.
	ErrDirective = errors.New("xmlx: the document has a directive")
)

// Unmarshal reads one document into v as xml.Unmarshal does. One with more
// than most elements and attributes, however deep, is refused before
// anything is built: small ones take many times their size in memory. Limit
// the bytes where they are read.
func Unmarshal(data []byte, v any, most int) error {
	d := xml.NewDecoder(bytes.NewReader(data))
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil } // judged below
	for {
		t, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		switch t := t.(type) {
		case xml.StartElement:
			if most -= 1 + len(t.Attr); most < 0 {
				return ErrTooMany
			}
		case xml.Directive:
			return ErrDirective
		}
	}
	return xml.Unmarshal(data, v)
}
