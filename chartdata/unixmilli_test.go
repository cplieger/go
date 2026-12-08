package chartdata_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/chartdata/v2"
	"github.com/cplieger/go/measure/v2"
)

// TestWireIntegersFitAJSNumber walks every field of WireTypes: each integer
// on the wire declares a Range within ±(2^53-1), the integers a JavaScript
// number holds exactly, which wiregen refuses to generate an integer without.
// The six found are the instants in Unix milliseconds.
func TestWireIntegersFitAJSNumber(t *testing.T) {
	t.Parallel()
	const safe = 1<<53 - 1
	type ranged interface{ Range() (lo, hi int64) }
	var found []string
	for _, typ := range chartdata.WireTypes() {
		for f := range typ.Fields() {
			ft := f.Type
			for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice {
				ft = ft.Elem()
			}
			if ft.Kind() < reflect.Int || ft.Kind() > reflect.Uintptr {
				continue
			}
			name := typ.Name() + "." + f.Name
			found = append(found, name)
			r, ok := reflect.TypeAssert[ranged](reflect.Zero(ft))
			if !ok {
				t.Errorf("%s has type %s, which declares no Range, so it can pass 2^53-1", name, ft)
				continue
			}
			if lo, hi := r.Range(); lo < -safe || hi > safe {
				t.Errorf("%s ranges over [%d, %d], past ±(2^53-1)", name, lo, hi)
			}
		}
	}
	slices.Sort(found)
	want := []string{"BinsFrame.Resets", "CalendarFrame.Start", "FrameEvent.At", "FrameTimes.At", "SeriesFrame.Resets", "StatesFrame.At"}
	if !slices.Equal(found, want) {
		t.Errorf("the integers on the wire are %v, want the six instants %v", found, want)
	}
}

// v1Wire holds the JSON chartdata v1.0.0 wrote for each value of
// v1WireValues, one "name<TAB>json" line each. It is never regenerated: v2
// changed the instants' Go type, never their wire.
const v1Wire = "testdata/v1-wire.golden"

// v1WireValues is one frame of each kind, one event of each kind, and a
// time-axis BinsFrame with resets, the one instant field no fixture sets.
func v1WireValues(t *testing.T) []fixture {
	t.Helper()
	all := slices.Concat(frameFixtures(t), eventFixtures(t))
	return append(all, named("frame-bins-time")(chartdata.NewBinsFrame(gauge("runs", measure.UnitCount), chartdata.AxisTime,
		[]chartdata.Bin{{From: -86_400_000, To: 0}, {From: 0, To: 86_400_000}},
		[]chartdata.Series{{Key: "runs", Values: []float64{3, 4}}},
		chartdata.WithResets(time.UnixMilli(-86_400_000), time.UnixMilli(1<<53-1)))))
}

func TestTheWireIsV1s(t *testing.T) {
	t.Parallel()
	f, err := os.Open(v1Wire)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	want := map[string]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		name, line, _ := strings.Cut(sc.Text(), "\t")
		want[name] = line
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	values := v1WireValues(t)
	if len(values) != len(want) {
		t.Errorf("%s holds %d values, want %d", v1Wire, len(want), len(values))
	}
	for _, v := range values {
		if v.err != nil {
			t.Fatalf("%s: building it: %v", v.name, v.err)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v.value); err != nil {
			t.Fatalf("%s: encode: %v", v.name, err)
		}
		if got := strings.TrimSuffix(buf.String(), "\n"); got != want[v.name] {
			t.Errorf("%s encodes unlike v1, whose wire %s holds\n got %s\nwant %s", v.name, v1Wire, got, want[v.name])
		}
	}
}
