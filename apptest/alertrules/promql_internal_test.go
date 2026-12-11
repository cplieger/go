package alertrules

import (
	"runtime"
	"testing"

	"github.com/cplieger/go/measure/v3"
)

func TestLinuxOnlyFamiliesAreServedOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("measure serves these families on Linux only")
	}
	fams, err := measure.NewRegistry("x").Gather(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range linuxOnly {
		if _, ok := measure.Find(fams, name); !ok {
			t.Errorf("a fresh registry on Linux does not serve %s", name)
		}
	}
}
