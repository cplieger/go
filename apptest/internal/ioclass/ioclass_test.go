package ioclass_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/apptest/internal/ioclass"
)

func TestOfKeepsOnlyTheClass(t *testing.T) {
	const canary = "canary-0451"
	_, missing := os.ReadFile(filepath.Join(t.TempDir(), canary))
	tests := []struct {
		err  error
		want error
	}{
		{missing, fs.ErrNotExist},
		{&fs.PathError{Op: "open", Path: canary, Err: fs.ErrPermission}, fs.ErrPermission},
		{fmt.Errorf("%s: %w", canary, fs.ErrInvalid), fs.ErrInvalid},
		{fmt.Errorf("%s: %w", canary, context.Canceled), context.Canceled},
		{fmt.Errorf("%s: %w", canary, context.DeadlineExceeded), context.DeadlineExceeded},
		{errors.New(canary), ioclass.ErrOther},
	}
	for _, tt := range tests {
		got := ioclass.Of(tt.err)
		if !errors.Is(got, tt.want) || got.Error() != tt.want.Error() {
			t.Errorf("Of(%q) = %q, want the class %q alone", tt.err, got, tt.want)
		}
	}
}
