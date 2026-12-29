package filesafe

import (
	"fmt"
	"testing"
)

func TestReachString(t *testing.T) {
	tests := map[string]struct {
		got  fmt.Stringer
		want string
	}{
		"a directory reached by group bits": {
			got:  Reach{Kind: ReachDir, Principals: PrincipalGroupBits},
			want: "directory reachable by group bits",
		},
		"a file reached by every class": {
			got: Reach{Kind: ReachFile, Principals: PrincipalNamedUser | PrincipalNamedGroup |
				PrincipalOwningGroup | PrincipalEveryone | PrincipalGroupBits | PrincipalOtherBits},
			want: "file reachable by named user, named group, owning group, everyone, group bits, other bits",
		},
		"an unproven reach": {got: Reach{Kind: ReachUnproven}, want: "reach unproven"},
		"an unproven reach with the mode bits shown": {
			got:  Reach{Kind: ReachUnproven, Principals: PrincipalGroupBits | PrincipalOtherBits},
			want: "reach unproven; observed group bits, other bits",
		},
		"the unproven kind":    {got: ReachUnproven, want: "unproven"},
		"no class":             {got: PrincipalClass(0), want: "none"},
		"a bit no class names": {got: PrincipalEveryone | PrincipalClass(0x80), want: "everyone, PrincipalClass(0x80)"},
		"the zero kind":        {got: ReachKind(0), want: "ReachKind(0)"},
		"an unknown kind":      {got: ReachKind(9), want: "ReachKind(9)"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := tc.got.String(); got != tc.want {
				t.Errorf("String() = %q, want %q", got, tc.want)
			}
		})
	}
}
