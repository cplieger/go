package jsonx_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/core/jsonx"
)

// productionLimits are the bounds the first adopter runs: the transport's own
// 8 MiB body cap, and the element bound it already names.
func productionLimits() jsonx.Limits {
	return jsonx.Limits{MaxBytes: 8 << 20, MaxElements: 500_000, MaxDepth: 64}
}

// legitimateBody is a plausible API response just under the 8 MiB cap: records
// with short field names and long text values, so the bytes come from scalars
// rather than from element count.
var legitimateBody = sync.OnceValue(func() []byte {
	const target = 8 << 20
	pad := strings.Repeat("x", 800)
	var b strings.Builder
	b.Grow(target)
	b.WriteByte('[')
	for i := 0; ; i++ {
		rec := `{"id":` + strconv.Itoa(i) + `,"name":"` + pad + `","ok":true,"n":` + strconv.Itoa(i*7) + `}`
		if b.Len()+len(rec)+2 > target {
			break
		}
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(rec)
	}
	b.WriteByte(']')
	return []byte(b.String())
})

// elementBoundBody carries exactly the default element bound, as an array of
// numbers: the cheapest shape per element.
var elementBoundBody = sync.OnceValue(func() []byte {
	const n = 100_000
	var b strings.Builder
	b.WriteByte('[')
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(i % 1000))
	}
	b.WriteByte(']')
	return []byte(b.String())
})

// hostileBody fills the byte cap with empty objects, the shape with the widest
// gap between wire size and decoded size.
var hostileBody = sync.OnceValue(func() []byte {
	const objects = 2_796_181
	var b strings.Builder
	b.Grow(3*objects + 2)
	b.WriteByte('[')
	for i := range objects {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("{}")
	}
	b.WriteByte(']')
	return []byte(b.String())
})

func BenchmarkUnmarshalAtByteBound(b *testing.B) {
	body := legitimateBody()
	lim := productionLimits()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		var got []map[string]any
		if err := jsonx.Unmarshal(body, &got, lim); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkJSONUnmarshalAtByteBound(b *testing.B) {
	body := legitimateBody()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		var got []map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkJSONDecoderAtByteBound prices UseNumber apart from the streaming
// decoder the decode half runs: the same body and destination with it on and off.
func BenchmarkJSONDecoderAtByteBound(b *testing.B) {
	body := legitimateBody()
	for _, useNumber := range []bool{true, false} {
		b.Run("UseNumber="+strconv.FormatBool(useNumber), func(b *testing.B) {
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				dec := json.NewDecoder(bytes.NewReader(body))
				if useNumber {
					dec.UseNumber()
				}
				var got []map[string]any
				if err := dec.Decode(&got); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkUnmarshalAtElementBound(b *testing.B) {
	body := elementBoundBody()
	lim := jsonx.Limits{MaxBytes: 8 << 20, MaxElements: 100_000, MaxDepth: 64}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		var got []json.Number
		if err := jsonx.Unmarshal(body, &got, lim); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkUnmarshalRefusesHostileBody reports no throughput: the element
// bound stops the walk partway through the body, so bytes per second over the
// whole body would improve with every unread byte added to its tail.
func BenchmarkUnmarshalRefusesHostileBody(b *testing.B) {
	body := hostileBody()
	lim := jsonx.Limits{MaxBytes: 8 << 20, MaxElements: 100_000, MaxDepth: 64}
	b.ReportAllocs()
	for b.Loop() {
		var got any
		err := jsonx.Unmarshal(body, &got, lim)
		var limit *jsonx.LimitError
		if !errors.As(err, &limit) || limit.Kind != jsonx.KindElements {
			b.Fatalf("Unmarshal of the hostile body = %v, want the element bound", err)
		}
	}
}

func BenchmarkJSONUnmarshalBuildsHostileBody(b *testing.B) {
	body := hostileBody()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		var got any
		if err := json.Unmarshal(body, &got); err != nil {
			b.Fatal(err)
		}
	}
}

// siblingsBody renders an array of one object of lead members followed by n
// one-member objects, all at depth 2.
func siblingsBody(lead, n int) []byte {
	var b strings.Builder
	b.WriteString(`[{`)
	for i := range lead {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"k` + strconv.Itoa(i) + `":1`)
	}
	b.WriteByte('}')
	for range n {
		b.WriteString(`,{"a":1}`)
	}
	b.WriteByte(']')
	return []byte(b.String())
}

// BenchmarkUnmarshalWideThenNarrowSiblings is one 10,000-member object then
// 20,000 one-member siblings; BenchmarkUnmarshalNarrowSiblings is the same
// 20,000 siblings after a one-member lead. Only the lead differs, charging
// 10,000 elements against 1, so the gap between the two is that lead's own
// cost. The directory work this bounds, a wide lead taxing every sibling after
// it, would open a gap far wider than one lead can account for.
func BenchmarkUnmarshalWideThenNarrowSiblings(b *testing.B) {
	benchSiblings(b, siblingsBody(10_000, 20_000))
}

func BenchmarkUnmarshalNarrowSiblings(b *testing.B) {
	benchSiblings(b, siblingsBody(1, 20_000))
}

func benchSiblings(b *testing.B, body []byte) {
	b.Helper()
	lim := productionLimits()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if err := jsonx.Unmarshal(body, new(any), lim); err != nil {
			b.Fatal(err)
		}
	}
}
