// Package xmlx reads XML from another program, such as a feed, with a limit
// on what it can cost.
package xmlx

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"

	"github.com/cplieger/go/core/textsafe"
)

var (
	// ErrTooMany is a document with more elements and attributes than allowed.
	ErrTooMany = errors.New("xmlx: the document has too many elements")
	// ErrDirective is a document with a DOCTYPE or another directive, which
	// no feed needs.
	ErrDirective = errors.New("xmlx: the document has a directive")
)

// Unmarshal reads one document in UTF-8 into v as xml.Unmarshal does; one that
// names another encoding is an error. One with more
// than most elements and attributes, however deep, is refused before
// anything is built: small ones take many times their size in memory. Limit
// the bytes where they are read.
func Unmarshal(data []byte, v any, most int) error {
	if err := check(data, most); err != nil {
		return err
	}
	if err := xml.Unmarshal(data, v); err != nil {
		return &docError{err}
	}
	return nil
}

// docError is an error of encoding/xml, which can repeat a name as long as the
// document.
type docError struct{ err error }

func (e *docError) Error() string { return textsafe.Line(e.err.Error(), 200) }
func (e *docError) Unwrap() error { return e.err }

func check(data []byte, most int) error {
	d := xml.NewDecoder(bytes.NewReader(data))
	for {
		t, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return &docError{err}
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
}
