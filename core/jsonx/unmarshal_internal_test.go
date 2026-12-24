package jsonx

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// wideObject renders one object of n distinct members.
func wideObject(n int) string {
	var b strings.Builder
	b.WriteByte('{')
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"k` + strconv.Itoa(i) + `":1`)
	}
	b.WriteByte('}')
	return b.String()
}

// TestAWideObjectsNameSetIsNotReusedBySiblings pins the bound on directory
// work: clear walks a map's table directory, which a wide set keeps, so a wide
// object's set kept for its siblings would make each small sibling pay a walk
// sized by the wide one.
func TestAWideObjectsNameSetIsNotReusedBySiblings(t *testing.T) {
	t.Parallel()
	data := []byte(`[` + wideObject(4*maxReusedSeen) + `,{}]`)
	b := newBounder(data, DefaultLimits(), nil)
	if err := b.run(); err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
	if b.stack[1].seen != nil {
		t.Errorf("the depth-2 frame kept a name set of capacity for %d names, want it dropped", 4*maxReusedSeen)
	}
}

// TestASmallObjectsNameSetIsReusedBySiblings pins the other side of the
// threshold: a run of small siblings shares one set per depth.
func TestASmallObjectsNameSetIsReusedBySiblings(t *testing.T) {
	t.Parallel()
	data := []byte(`[` + wideObject(maxReusedSeen) + `,{}]`)
	b := newBounder(data, DefaultLimits(), nil)
	if err := b.run(); err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
	if b.stack[1].seen == nil {
		t.Error("the depth-2 frame dropped a name set at the reuse threshold, want it kept")
	}
}

// selfPointer points at itself, which no value decodes into.
type selfPointer *selfPointer

// TestAPlanOfASelfPointingTypeIsUnresolved pins that the plan walk stops on
// a pointer type that points at itself rather than following it forever.
func TestAPlanOfASelfPointingTypeIsUnresolved(t *testing.T) {
	t.Parallel()
	if p := planFor(reflect.TypeFor[selfPointer]()); p != unresolved {
		t.Fatalf("planFor(selfPointer) = %+v, want unresolved", p)
	}
	if err := applyBounds([]byte(`{}`), DefaultLimits(), reflect.TypeFor[selfPointer]()); err != nil {
		t.Fatalf("applyBounds({}, selfPointer) = %v, want nil", err)
	}
}

// TestSameTypeFollowsPointers pins sameType: two types match once their
// pointers are followed, and a pointer cycle matches nothing.
func TestSameTypeFollowsPointers(t *testing.T) {
	t.Parallel()
	type intPointer *int
	for _, c := range []struct {
		t, at reflect.Type
		want  bool
	}{
		{reflect.TypeFor[int](), reflect.TypeFor[*int](), true},
		{reflect.TypeFor[**int](), reflect.TypeFor[int](), true},
		{reflect.TypeFor[intPointer](), reflect.TypeFor[int](), true},
		{reflect.TypeFor[int](), reflect.TypeFor[int64](), false},
		{reflect.TypeFor[selfPointer](), reflect.TypeFor[selfPointer](), false},
		{reflect.TypeFor[int](), reflect.TypeFor[selfPointer](), false},
	} {
		if got := sameType(c.t, c.at); got != c.want {
			t.Errorf("sameType(%v, %v) = %v, want %v", c.t, c.at, got, c.want)
		}
	}
}
