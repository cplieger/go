package errcode_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
)

func TestRangeValid(t *testing.T) {
	t.Parallel()
	const safe = 1<<53 - 1
	for _, tc := range []struct {
		name string
		in   errcode.Range
		want bool
	}{
		{name: "both bounds", in: errcode.Range{Min: new(int64(1)), Max: new(int64(64)), Of: errcode.RangeCharacters}, want: true},
		{name: "no bounds", in: errcode.Range{Of: errcode.RangeItems}, want: true},
		{name: "min alone", in: errcode.Range{Min: new(int64(0)), Of: errcode.RangeBytes}, want: true},
		{name: "equal bounds", in: errcode.Range{Min: new(int64(3)), Max: new(int64(3)), Of: errcode.RangeValue}, want: true},
		{name: "min above max", in: errcode.Range{Min: new(int64(5)), Max: new(int64(4)), Of: errcode.RangeValue}, want: false},
		{name: "largest safe bounds", in: errcode.Range{Min: new(int64(-safe)), Max: new(int64(safe)), Of: errcode.RangeValue}, want: true},
		{name: "max past safe", in: errcode.Range{Max: new(int64(safe + 1)), Of: errcode.RangeValue}, want: false},
		{name: "min past safe", in: errcode.Range{Min: new(int64(-safe - 1)), Of: errcode.RangeValue}, want: false},
		{name: "unknown unit", in: errcode.Range{Of: "seconds"}, want: false},
		{name: "no unit", in: errcode.Range{Min: new(int64(1))}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.in.Valid(); got != tc.want {
				t.Errorf("Range.Valid() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestFieldValid(t *testing.T) {
	t.Parallel()
	good := &errcode.Range{Min: new(int64(1)), Max: new(int64(9)), Of: errcode.RangeValue}
	for _, tc := range []struct {
		name string
		in   errcode.Field
		want bool
	}{
		{name: "one member", in: errcode.Field{Path: "name", Code: errcode.FieldRequired}, want: true},
		{name: "nested members", in: errcode.Field{Path: "settings.export_dir", Code: errcode.FieldPattern}, want: true},
		{name: "list index", in: errcode.Field{Path: "items[2].key", Code: errcode.FieldDuplicate}, want: true},
		{name: "map key holding a dot", in: errcode.Field{Path: "custom[host.reenrol_required]", Code: errcode.FieldEnum}, want: true},
		{name: "two elements", in: errcode.Field{Path: "grid[1][2]", Code: errcode.FieldMalformed}, want: true},
		{name: "non-ASCII key", in: errcode.Field{Path: "labels[café]", Code: errcode.FieldUnknown}, want: true},
		{name: "a row's own code", in: errcode.Field{Path: "username", Code: "auth_username_taken"}, want: true},
		{name: "range with bounds", in: errcode.Field{Path: "port", Code: errcode.FieldRange, Range: good}, want: true},
		{name: "range without bounds", in: errcode.Field{Path: "port", Code: errcode.FieldRange}, want: true},
		{name: "digits inside members", in: errcode.Field{Path: "item2.a1_b2", Code: errcode.FieldRequired}, want: true},
		{name: "128 bytes of two-byte runes", in: errcode.Field{Path: "m[" + strings.Repeat("\u00e9", 64) + "]", Code: errcode.FieldUnknown}, want: true},
		{name: "130 bytes of two-byte runes", in: errcode.Field{Path: "m[" + strings.Repeat("\u00e9", 65) + "]", Code: errcode.FieldUnknown}, want: false},
		{name: "space in element", in: errcode.Field{Path: "m[a b]", Code: errcode.FieldUnknown}, want: true},
		{name: "last C0 control in element", in: errcode.Field{Path: "m[a\x1fb]", Code: errcode.FieldUnknown}, want: false},
		{name: "DEL in element", in: errcode.Field{Path: "m[a\x7fb]", Code: errcode.FieldUnknown}, want: false},
		{name: "last C1 control in element", in: errcode.Field{Path: "m[a\u009fb]", Code: errcode.FieldUnknown}, want: false},
		{name: "first rune past C1 in element", in: errcode.Field{Path: "m[a\u00a0b]", Code: errcode.FieldUnknown}, want: true},
		{name: "open bracket inside element", in: errcode.Field{Path: "m[a[b]", Code: errcode.FieldUnknown}, want: false},
		{name: "z and the digit edges in members", in: errcode.Field{Path: "zz0.a9", Code: errcode.FieldRequired}, want: true},
		{name: "A and Z edges in members", in: errcode.Field{Path: "AZ.Za", Code: errcode.FieldRequired}, want: true},
		{name: "member led by the byte before A", in: errcode.Field{Path: "@a", Code: errcode.FieldRequired}, want: false},
		{name: "member holding a backslash", in: errcode.Field{Path: "a\\b", Code: errcode.FieldRequired}, want: false},
		{name: "member led by the byte after z", in: errcode.Field{Path: "{a", Code: errcode.FieldRequired}, want: false},
		{name: "member holding the byte before a", in: errcode.Field{Path: "a`b", Code: errcode.FieldRequired}, want: false},
		{name: "member holding a caret", in: errcode.Field{Path: "a^b", Code: errcode.FieldRequired}, want: false},
		{name: "member holding a closing bracket", in: errcode.Field{Path: "a]b", Code: errcode.FieldRequired}, want: false},
		{name: "tilde in element", in: errcode.Field{Path: "m[a~b]", Code: errcode.FieldUnknown}, want: true},
		{name: "replacement character in element", in: errcode.Field{Path: "m[\ufffd]", Code: errcode.FieldUnknown}, want: true},
		{name: "128-byte element", in: errcode.Field{Path: "m[" + strings.Repeat("k", 128) + "]", Code: errcode.FieldUnknown}, want: true},
		{name: "129-byte element", in: errcode.Field{Path: "m[" + strings.Repeat("k", 129) + "]", Code: errcode.FieldUnknown}, want: false},
		{name: "empty element", in: errcode.Field{Path: "m[]", Code: errcode.FieldUnknown}, want: false},
		{name: "unclosed element", in: errcode.Field{Path: "m[key", Code: errcode.FieldUnknown}, want: false},
		{name: "element without a member", in: errcode.Field{Path: "[0]", Code: errcode.FieldUnknown}, want: false},
		{name: "nested bracket", in: errcode.Field{Path: "m[a[b]]", Code: errcode.FieldUnknown}, want: false},
		{name: "slash in element", in: errcode.Field{Path: "m[a/b]", Code: errcode.FieldUnknown}, want: false},
		{name: "newline in element", in: errcode.Field{Path: "m[a\nb]", Code: errcode.FieldUnknown}, want: false},
		{name: "C1 control in element", in: errcode.Field{Path: "m[a\u0085b]", Code: errcode.FieldUnknown}, want: false},
		{name: "invalid UTF-8 in element", in: errcode.Field{Path: "m[a\xffb]", Code: errcode.FieldUnknown}, want: false},
		{name: "empty path", in: errcode.Field{Code: errcode.FieldRequired}, want: false},
		{name: "camel-case member", in: errcode.Field{Path: "subscription.expirationTime", Code: errcode.FieldMalformed}, want: true},
		{name: "upper-case members", in: errcode.Field{Path: "Name.ZZ9[0]", Code: errcode.FieldRequired}, want: true},
		{name: "member led by a non-ASCII letter", in: errcode.Field{Path: "\u00e9t\u00e9", Code: errcode.FieldRequired}, want: false},
		{name: "member holding a hyphen", in: errcode.Field{Path: "q-key", Code: errcode.FieldRequired}, want: false},
		{name: "member led by a digit", in: errcode.Field{Path: "2fa", Code: errcode.FieldRequired}, want: false},
		{name: "member led by an underscore", in: errcode.Field{Path: "_id", Code: errcode.FieldRequired}, want: false},
		{name: "empty segment", in: errcode.Field{Path: "a..b", Code: errcode.FieldRequired}, want: false},
		{name: "trailing dot", in: errcode.Field{Path: "a.", Code: errcode.FieldRequired}, want: false},
		{name: "text after an element", in: errcode.Field{Path: "a[0]b", Code: errcode.FieldRequired}, want: false},
		{name: "code outside the grammar", in: errcode.Field{Path: "name", Code: "Required"}, want: false},
		{name: "no code", in: errcode.Field{Path: "name"}, want: false},
		{name: "range on another code", in: errcode.Field{Path: "port", Code: errcode.FieldMalformed, Range: good}, want: false},
		{name: "invalid range", in: errcode.Field{Path: "port", Code: errcode.FieldRange, Range: &errcode.Range{Of: "seconds"}}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.in.Valid(); got != tc.want {
				t.Errorf("Field{Path: %q, Code: %q}.Valid() = %t, want %t", tc.in.Path, string(tc.in.Code), got, tc.want)
			}
		})
	}
}

func TestRangeUnitValuesListsTheUnits(t *testing.T) {
	t.Parallel()
	want := []string{"value", "characters", "bytes", "items"}
	if got := errcode.RangeValue.Values(); !slices.Equal(got, want) {
		t.Errorf("RangeValue.Values() = %q, want %q", got, want)
	}
	got := errcode.RangeUnit("").Values()
	if !slices.Equal(got, want) {
		t.Errorf("RangeUnit.Values() = %q, want %q", got, want)
	}
	for _, u := range got {
		if !(errcode.Range{Of: errcode.RangeUnit(u)}).Valid() {
			t.Errorf("unit %q from Values is refused by Range.Valid", u)
		}
	}
	got[0] = "changed"
	if errcode.RangeUnit("").Values()[0] != "value" {
		t.Error("RangeUnit.Values returned a shared slice")
	}
}

func TestFieldCodesAreCodes(t *testing.T) {
	t.Parallel()
	for _, c := range []errcode.Code{
		errcode.FieldMalformed, errcode.FieldRequired, errcode.FieldUnknown, errcode.FieldEnum,
		errcode.FieldUnion, errcode.FieldRange, errcode.FieldPattern, errcode.FieldDuplicate,
	} {
		if !c.Valid() {
			t.Errorf("field code %q is not in Code's grammar", string(c))
		}
	}
}

func TestFieldErrorsTextIsACount(t *testing.T) {
	t.Parallel()
	const key = "secret-map-key"
	for _, tc := range []struct {
		name string
		in   errcode.FieldErrors
		want string
	}{
		{name: "one", in: errcode.FieldErrors{{Path: "m[" + key + "]", Code: errcode.FieldUnknown}}, want: "errcode: 1 field refused"},
		{name: "two", in: errcode.FieldErrors{{Path: "a", Code: errcode.FieldRequired}, {Path: "m[" + key + "]", Code: errcode.FieldUnknown}}, want: "errcode: 2 fields refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var err error = tc.in
			if got := err.Error(); got != tc.want || strings.Contains(got, key) {
				t.Errorf("FieldErrors.Error() = %q, want %q", got, tc.want)
			}
		})
	}
}
