package masked

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
)

func TestSecret(t *testing.T) {
	s := NewSecret("geheim")
	if s.Reveal() != "geheim" || s.IsZero() || !NewSecret("").IsZero() || (Secret{}).Reveal() != "" || (Secret{}).String() != "" {
		t.Error("a Secret does not keep its text, or none is something")
	}
	if !s.Equal(NewSecret("geheim")) || s.Equal(NewSecret("Geheim")) || s.Equal(Secret{}) || !(Secret{}).Equal(NewSecret("")) {
		t.Error("Equal is wrong")
	}
	if reflect.TypeFor[Secret]().Comparable() {
		t.Error("== compiles, and says that two equal secrets differ")
	}
}

// Whatever prints it, however deep it lies, the text does not show.
func TestPrinting(t *testing.T) {
	s := NewSecret("geheim")
	type hidden struct {
		s  Secret
		p  *Secret
		in struct{ m map[string]Secret }
	}
	h := hidden{s: s, p: &s}
	h.in.m = map[string]Secret{"a": s}
	type shown struct {
		S Secret
		P *Secret
		L []Secret `xml:"L>S"`
	}
	o := shown{s, &s, []Secret{s}}
	var out bytes.Buffer
	for _, v := range []any{s, &s, h, &h, []Secret{s}, o, map[string]any{"a": o}, fmt.Errorf("with %v and %w", s, fmt.Errorf("%q", s))} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			fmt.Fprintf(&out, verb+"\n", v)
		}
		slog.New(slog.NewJSONHandler(&out, nil)).Info("x", "v", v)
		slog.New(slog.NewTextHandler(&out, nil)).Info("x", "v", v)
		_ = json.NewEncoder(&out).Encode(v)
	}
	if err := xml.NewEncoder(&out).Encode(o); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"geheim", hex.EncodeToString([]byte("geheim")), "103 101 104", "Z2VoZWlt"} {
		if i := strings.Index(out.String(), bad); i >= 0 {
			t.Errorf("shown as %q in %q", bad, out.String()[max(i-60, 0):i+20])
		}
	}
	if !strings.Contains(out.String(), `"S":"[redacted]"`) {
		t.Error("JSON does not say that something was left out")
	}
}
