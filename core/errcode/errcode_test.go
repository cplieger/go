package errcode_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
)

func TestCodeValid(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   errcode.Code
		want bool
	}{
		{name: "digit leads", in: "2fa_required", want: true},
		{name: "one letter", in: "a", want: true},
		{name: "empty", in: "", want: false},
		{name: "one uppercase letter", in: "A", want: false},
		{name: "hyphen", in: "2fa-required", want: false},
		{name: "one space", in: " ", want: false},
		{name: "fleet code", in: "host_not_allowed", want: true},
		{name: "underscore leads", in: "_leading_underscore", want: true},
		{name: "digit leads a bare word", in: "9lives", want: true},
		{name: "letters digits and underscores throughout", in: "a_b_c_1_2_3", want: true},
		{name: "interior space", in: "host not allowed", want: false},
		{name: "all uppercase", in: "HOST_NOT_ALLOWED", want: false},
		{name: "dots", in: "host.not.allowed", want: false},
		{name: "trailing colon", in: "host_not_allowed:", want: false},
		{name: "tab", in: "host\tnot", want: false},
		{name: "newline", in: "host\nnot", want: false},
		{name: "non-ASCII multibyte rune", in: "héllo", want: false},
		{name: "one kibibyte of letters", in: errcode.Code(strings.Repeat("a", 1024)), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.in.Valid(); got != tc.want {
				t.Errorf("Code(%q).Valid() = %t, want %t", string(tc.in), got, tc.want)
			}
		})
	}
}

// A consumer's positional Spec literal breaks if the field order changes, so
// this conversion holds the names, the types and their positions.
var _ = struct {
	Remediation string
	Status      int
	NoEffect    bool
	RetryAfter  time.Duration
}(errcode.Spec{})

func TestSpecZeroValueMeansUnset(t *testing.T) {
	t.Parallel()
	var spec errcode.Spec
	if spec.Remediation != "" {
		t.Errorf("zero Spec.Remediation = %q, want the empty string", spec.Remediation)
	}
	if spec.Status != 0 {
		t.Errorf("zero Spec.Status = %d, want 0, which means unset rather than a status", spec.Status)
	}
	if spec.NoEffect {
		t.Error("zero Spec.NoEffect = true, want false: a refusal is resendable only when its spec says so")
	}
	if spec.RetryAfter != 0 {
		t.Errorf("zero Spec.RetryAfter = %v, want 0, which means that the code names no wait", spec.RetryAfter)
	}
}
