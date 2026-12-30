package httpclient_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
)

func TestCauseWord(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("plexapi: %w", syscall.ECONNREFUSED), "refused"},
		{io.ErrUnexpectedEOF, "reset"},
		{context.DeadlineExceeded, "timeout"},
		{httpclient.NewStatusError(401, 0), ""},
		{errors.New("no key"), ""},
		{nil, ""},
	} {
		if got := httpclient.CauseWord(c.err); got != c.want {
			t.Errorf("CauseWord(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}
