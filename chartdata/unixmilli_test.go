package chartdata_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/chartdata/v2"
	"github.com/cplieger/go/measure/v2"
)

// TestWireIntegersFitAJSNumber walks every field of WireTypes: an integer
// whose Go kind can pass ±(2^53-1), the integers a JavaScript number holds
// exactly, must declare a Range within it. The six instants in Unix
// milliseconds must have UnixMilli's exact types, so the walk is not vacuous.
func TestWireIntegersFitAJSNumber(t *testing.T) {
	t.Parallel()
	const safe = 1<<53 - 1
	if lo, hi := chartdata.UnixMilli(0).Range(); lo != -safe || hi != safe {
		t.Errorf("UnixMilli ranges over [%d, %d], want ±(2^53-1)", lo, hi)
	}
	ms := reflect.TypeFor[chartdata.UnixMilli]()
	instants := map[string]reflect.Type{
		"FrameEvent.At":       reflect.PointerTo(ms),
		"SeriesFrame.Resets":  reflect.SliceOf(ms),
		"BinsFrame.Resets":    reflect.SliceOf(ms),
		"CalendarFrame.Start": ms,
		"FrameTimes.At":       reflect.SliceOf(ms),
		"StatesFrame.At":      reflect.SliceOf(ms),
	}
	type ranged interface{ Range() (lo, hi int64) }
	for _, typ := range chartdata.WireTypes() {
		for f := range typ.Fields() {
			name := typ.Name() + "." + f.Name
			if want, ok := instants[name]; ok {
				if f.Type != want {
					t.Errorf("%s has type %s, want %s", name, f.Type, want)
				}
				delete(instants, name)
			}
			ft := f.Type
			for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice {
				ft = ft.Elem()
			}
			switch ft.Kind() {
			case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64, reflect.Uintptr:
			default:
				continue
			}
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
	for _, name := range slices.Sorted(maps.Keys(instants)) {
		t.Errorf("WireTypes holds no field %s, an instant in Unix milliseconds", name)
	}
}

// v1Wire holds the JSON chartdata v1 wrote for each value of v1WireValues,
// one "name<TAB>json" line each.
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

// TestTheWireIsV1s checks every value still encodes as v1 did, against bytes
// nothing regenerates: UPDATE_GOLDEN rewrites contract/fixtures from the
// constructors, so TestTheFixturesAreCurrent passes a changed encoding once the
// fixtures are refreshed.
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
