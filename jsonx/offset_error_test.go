package jsonx_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/cplieger/go/jsonx"
)

type nameField struct{ Name int }

type aField struct{ A int }

// positionedCase is one refusal with a position: the sentinel it matches, the
// byte offset it reports and its exact text.
type positionedCase struct {
	name     string
	decode   func() error
	sentinel error
	offset   int
	text     string
}

func positionedCases() []positionedCase {
	unmarshal := func(body string, v any, lim jsonx.Limits) func() error {
		return func() error { return jsonx.Unmarshal([]byte(body), v, lim) }
	}
	preflight := func(body string) func() error {
		return func() error { return jsonx.Preflight(strings.NewReader(body)) }
	}
	return []positionedCase{
		{
			"a malformed byte at index 1", unmarshal(`[x]`, new(any), jsonx.Limits{}),
			jsonx.ErrMalformed, 1, "jsonx: malformed JSON: last complete token ends at byte 1",
		},
		{
			"a malformed byte at index 0", unmarshal(`x`, new(any), jsonx.Limits{}),
			jsonx.ErrMalformed, 0, "jsonx: malformed JSON: last complete token ends at byte 0",
		},
		{
			"a malformed byte after a complete token", unmarshal(`[1,x]`, new(any), jsonx.Limits{}),
			jsonx.ErrMalformed, 2, "jsonx: malformed JSON: last complete token ends at byte 2",
		},
		{
			"invalid UTF-8 in a string opening at byte 1", unmarshal("[\"\xff\"]", new(any), jsonx.Limits{}),
			jsonx.ErrInvalidUTF8, 1, "jsonx: invalid Unicode text in a string: in the string after byte 1",
		},
		{
			"a noncharacter in a string opening at byte 1",
			unmarshal(`["\ufffe"]`, new(any), jsonx.Limits{RefuseNoncharacters: true}),
			jsonx.ErrInvalidUTF8, 1, "jsonx: invalid Unicode text in a string: in the string after byte 1",
		},
		{
			"a repeated map key whose name starts at byte 7", unmarshal(`{"a":1,"a":2}`, new(any), jsonx.Limits{}),
			jsonx.ErrDuplicateKey, 7, `jsonx: duplicate object key: "a"`,
		},
		{
			"a repeated struct field whose name starts at byte 10",
			unmarshal(`{"Name":1,"name":2}`, new(nameField), jsonx.Limits{}),
			jsonx.ErrDuplicateKey, 10, `jsonx: duplicate object key: "name"`,
		},
		{
			"trailing data starting at byte 8", unmarshal(`{"a":1} x`, new(any), jsonx.Limits{}),
			jsonx.ErrTrailingData, 8, "jsonx: trailing data after top-level value",
		},
		{
			"trailing data right after a scalar", unmarshal(`1x`, new(any), jsonx.Limits{}),
			jsonx.ErrTrailingData, 1, "jsonx: trailing data after top-level value",
		},
		{
			"an unknown field whose name starts at byte 7",
			unmarshal(`{"a":1,"zz":2}`, new(aField), jsonx.Limits{RefuseUnknownFields: true}),
			jsonx.ErrUnknownField, 7, "jsonx: object member names no struct field: the member name ending at byte 11",
		},
		{
			"a Preflight repeated key whose name starts at byte 8", preflight(`{"a":1, "A":2}`),
			jsonx.ErrDuplicateKey, 8, `jsonx: duplicate object key: "A"`,
		},
		{
			"Preflight garbage starting at byte 3", preflight(`{} x`),
			jsonx.ErrTrailingData, 3,
			"jsonx: trailing data after top-level value: invalid character 'x' looking for beginning of value",
		},
		{
			"a Preflight second value starting at byte 3", preflight(`{} {}`),
			jsonx.ErrTrailingData, 3, "jsonx: trailing data after top-level value",
		},
	}
}

func TestPositionedRefusalMatchesItsSentinel(t *testing.T) {
	for _, tc := range positionedCases() {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.decode(); !errors.Is(err, tc.sentinel) {
				t.Fatalf("error = %v, want errors.Is %v", err, tc.sentinel)
			}
		})
	}
}

func TestPositionedRefusalReportsItsOffset(t *testing.T) {
	for _, tc := range positionedCases() {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.decode()
			oe, ok := errors.AsType[*jsonx.OffsetError](err)
			if !ok {
				t.Fatalf("error = %v (%T), want an *OffsetError", err, err)
			}
			if oe.Offset != tc.offset {
				t.Errorf("Offset = %d, want %d", oe.Offset, tc.offset)
			}
			if oe.Err != tc.sentinel || errors.Unwrap(oe) != tc.sentinel {
				t.Errorf("Err = %v, Unwrap = %v, want both %v", oe.Err, errors.Unwrap(oe), tc.sentinel)
			}
		})
	}
}

func TestPositionedRefusalTextIsUnchanged(t *testing.T) {
	for _, tc := range positionedCases() {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.decode().Error(); got != tc.text {
				t.Errorf("Error() = %q, want %q", got, tc.text)
			}
		})
	}
}
