package filesafe_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/core/filesafe"
)

func TestCauseOf(t *testing.T) {
	t.Parallel()
	for want, errs := range map[filesafe.Cause][]error{
		filesafe.CauseUnknown: {
			nil, errors.New("no space left on device"), filesafe.ErrAborted, syscall.EINVAL,
		},
		filesafe.CauseNotFound:     {fs.ErrNotExist, syscall.ENOENT},
		filesafe.CauseExists:       {fs.ErrExist, syscall.EEXIST, syscall.ENOTEMPTY},
		filesafe.CausePermission:   {fs.ErrPermission, syscall.EACCES, syscall.EPERM},
		filesafe.CauseFull:         {syscall.ENOSPC, syscall.EDQUOT, errors.Join(context.Canceled, syscall.ENOSPC)},
		filesafe.CauseTooLarge:     {filesafe.ErrFileTooLarge, syscall.EFBIG},
		filesafe.CauseReadOnly:     {syscall.EROFS},
		filesafe.CauseNotDirectory: {filesafe.ErrNotDirectory, syscall.ENOTDIR},
		filesafe.CauseNotRegular:   {filesafe.ErrNotRegular, syscall.EISDIR, syscall.ENXIO},
		filesafe.CauseSymlink:      {filesafe.ErrSymlinkTarget, syscall.ELOOP},
		filesafe.CauseNotOwned:     {filesafe.ErrNotOwned, fmt.Errorf("%w: %w", filesafe.ErrNotOwned, fs.ErrPermission)},
		filesafe.CauseMode:         {filesafe.ErrModeNotStored},
		filesafe.CauseRaced:        {filesafe.ErrRaced, fmt.Errorf("%w: %w", filesafe.ErrRaced, filesafe.ErrSymlinkTarget)},
		filesafe.CauseBusy:         {filesafe.ErrLeaseHeld, syscall.EBUSY, syscall.ETXTBSY, fmt.Errorf("%w: %w", filesafe.ErrLeaseHeld, context.Canceled)},
		filesafe.CauseExhausted:    {syscall.EMFILE, syscall.ENFILE, syscall.EAGAIN, syscall.ENOMEM},
		filesafe.CauseIO:           {syscall.EIO, syscall.ESTALE, syscall.EUCLEAN, syscall.EBADMSG, syscall.ECONNABORTED, syscall.ENOLCK, syscall.ENODEV, syscall.ENOTCONN, syscall.EHOSTDOWN, syscall.ETIMEDOUT},
		filesafe.CauseUnsupported:  {filesafe.ErrNoReplaceUnsupported, errors.ErrUnsupported, syscall.ENOSYS, fmt.Errorf("%w: %w", filesafe.ErrNoReplaceUnsupported, syscall.EPERM)},
		filesafe.CauseCanceled:     {context.Canceled, context.DeadlineExceeded, os.ErrDeadlineExceeded},
	} {
		for _, err := range errs {
			wrapped := fmt.Errorf("save: %w", &fs.PathError{Op: "open", Path: "/data/x", Err: err})
			if err == nil {
				wrapped = nil
			}
			if got, deep := filesafe.CauseOf(err), filesafe.CauseOf(wrapped); got != want || deep != want {
				t.Errorf("CauseOf(%v) = %v, and wrapped %v, want %v", err, got, deep, want)
			}
		}
	}
}

// The causes of what this package and os really answer.
func TestCauseOfRealFaults(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file, link := filepath.Join(dir, "file"), filepath.Join(dir, "link")
	if err := os.WriteFile(file, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	_, missing := os.Open(filepath.Join(dir, "missing"))
	_, below := os.Open(filepath.Join(file, "below"))
	_, large := filesafe.ReadBounded(t.Context(), file, 1)
	_, folder := filesafe.ReadBounded(t.Context(), dir, 10)
	_, _, followed := filesafe.OpenRegularNoFollow(link)
	_, full := func() (int, error) {
		f, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		return f.WriteString("x")
	}()
	for _, c := range []struct {
		err  error
		want filesafe.Cause
	}{
		{missing, filesafe.CauseNotFound},
		{os.Mkdir(file, 0o700), filesafe.CauseExists},
		{below, filesafe.CauseNotDirectory},
		{large, filesafe.CauseTooLarge},
		{folder, filesafe.CauseNotRegular},
		{followed, filesafe.CauseSymlink},
		{full, filesafe.CauseFull},
	} {
		if got := filesafe.CauseOf(c.err); got != c.want {
			t.Errorf("CauseOf(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// Alerts and stored states know the words, so none may change.
func TestCauseWordsStay(t *testing.T) {
	t.Parallel()
	for c, want := range []string{
		"unknown", "not_found", "exists", "permission", "full", "too_large", "read_only", "not_directory", "not_regular",
		"symlink", "not_owned", "mode", "raced", "busy", "exhausted", "io", "unsupported", "canceled",
	} {
		if got := filesafe.Cause(c).String(); got != want { //nolint:gosec // 18 of them
			t.Errorf("cause %d is %q, want %q", c, got, want)
		}
	}
}

func TestCauseWords(t *testing.T) {
	t.Parallel()
	names, sentences := map[string]bool{}, map[string]bool{}
	for c := filesafe.CauseUnknown; ; c++ {
		text, err := json.Marshal(c)
		if err != nil {
			if c != filesafe.CauseCanceled+1 || !strings.HasPrefix(c.String(), "Cause(") || c.Describe() != filesafe.CauseUnknown.Describe() {
				t.Errorf("after the last cause %d is %q, %q, %v", c, c, c.Describe(), err)
			}
			break
		}
		if want := `"` + c.String() + `"`; string(text) != want {
			t.Errorf("cause %d in JSON = %s, want %s", c, text, want)
		}
		if names[c.String()] || sentences[c.Describe()] || !strings.HasSuffix(c.Describe(), ".") {
			t.Errorf("%v: %q is taken twice or no sentence", c, c.Describe())
		}
		names[c.String()], sentences[c.Describe()] = true, true
	}
}
