package unpack

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/cplieger/go/unpack/internal/seal"
)

// noContext is the context check of a budget built without a context.
func noContext() error { return nil }

// pick reads entry i of data through Pick.
func pick(ctx context.Context, data []byte, l Limits, i int, opts ...Option) ([]byte, error) {
	return Pick(ctx, bytes.NewReader(data), int64(len(data)), l, func([]Entry) (int, error) { return i, nil }, opts...)
}

// entries is the list Pick gives for data.
func entries(t *testing.T, data []byte, l Limits, opts ...Option) ([]Entry, error) {
	t.Helper()
	var list []Entry
	listed := errors.New("listed")
	_, err := Pick(t.Context(), bytes.NewReader(data), int64(len(data)), l, func(es []Entry) (int, error) {
		list = es
		return 0, listed
	}, opts...)
	if err == listed { //nolint:errorlint // Pick answers choose's own error
		err = nil
	}
	return list, err
}

// sealed is an Option that reads kind with open.
func sealed(kind seal.Kind, open func(r io.Reader, maxDict uint32) (io.ReadCloser, error)) Option {
	return seal.New(kind, func(_ context.Context, r io.Reader, c seal.Call) (io.ReadCloser, error) { return open(r, c.MaxDict) })
}
