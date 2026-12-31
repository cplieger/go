package callgate_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/cplieger/go/callgate"
)

func TestFindRefusal(t *testing.T) {
	held := &callgate.RefusedError{Code: callgate.CodeHeld, Service: "sonarr"}
	paced := &callgate.RefusedError{Code: callgate.CodePaced, Service: "tmdb"}
	both := fmt.Errorf("two calls: %w", errors.Join(held, fmt.Errorf("the second: %w", paced)))
	for name, c := range map[string]struct {
		err  error
		want *callgate.RefusedError
	}{
		"the second of two":    {err: both, want: paced},
		"another code":         {err: held},
		"a bare sentinel":      {err: callgate.ErrPaced},
		"no refusal":           {err: errors.New("x")},
		"no error":             {},
		"a nil refusal inside": {err: errors.Join((*callgate.RefusedError)(nil), paced), want: paced},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := callgate.FindRefusal(c.err, callgate.CodePaced)
			if got != c.want || ok != (c.want != nil) {
				t.Errorf("FindRefusal = %v, %v, want %v", got, ok, c.want)
			}
		})
	}
}
