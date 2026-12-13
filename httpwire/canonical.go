package httpwire

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// canonicalJSON writes b, one JSON value the strict reader passed, in the
// fingerprint's canonical form: RFC 8785 for objects, strings and
// whitespace, and each number in canonicalNumber's form, since RFC 8785's
// IEEE 754 round trip (section 3.2.2.3) would merge integers past 2^53.
func canonicalJSON(b []byte) ([]byte, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	out, err := canonicalValue(dec, nil)
	if err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err == nil {
		return nil, errors.New("httpwire: more than one JSON value")
	}
	return out, nil
}

func canonicalValue(dec *jsontext.Decoder, out []byte) ([]byte, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	switch tok.Kind() {
	case '{':
		return canonicalObject(dec, out)
	case '[':
		out = append(out, '[')
		for i := 0; dec.PeekKind() != ']'; i++ {
			if i > 0 {
				out = append(out, ',')
			}
			if out, err = canonicalValue(dec, out); err != nil {
				return nil, err
			}
		}
		_, err = dec.ReadToken()
		return append(out, ']'), err
	case '"':
		return canonicalString(out, tok.String()), nil
	case '0':
		return append(out, canonicalNumber(tok.String())...), nil
	default:
		return append(out, tok.String()...), nil
	}
}

func canonicalObject(dec *jsontext.Decoder, out []byte) ([]byte, error) {
	type member struct {
		name  []uint16
		value []byte
	}
	var members []member
	for dec.PeekKind() != '}' {
		name, err := dec.ReadToken()
		if err != nil {
			return nil, err
		}
		m := member{name: utf16.Encode([]rune(name.String()))}
		m.value = canonicalString(m.value, name.String())
		m.value = append(m.value, ':')
		if m.value, err = canonicalValue(dec, m.value); err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	slices.SortFunc(members, func(a, b member) int { return slices.Compare(a.name, b.name) })
	out = append(out, '{')
	for i, m := range members {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, m.value...)
	}
	return append(out, '}'), nil
}

// canonicalString escapes s as RFC 8785 section 3.2.2.2 does.
func canonicalString(out []byte, s string) []byte {
	out = append(out, '"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			out = append(out, '\\', byte(r))
		case '\b':
			out = append(out, `\b`...)
		case '\f':
			out = append(out, `\f`...)
		case '\n':
			out = append(out, `\n`...)
		case '\r':
			out = append(out, `\r`...)
		case '\t':
			out = append(out, `\t`...)
		default:
			if r < 0x20 {
				out = append(out, `\u00`...)
				out = append(out, "0123456789abcdef"[r>>4], "0123456789abcdef"[r&0xf])
			} else {
				out = append(out, string(r)...)
			}
		}
	}
	return append(out, '"')
}

// canonicalNumber writes n, a JSON number, as its significant digits and
// the decimal exponent of the last one (0.00120 is 12e-4), any zero as 0.
// It works on the text, so its cost is linear in n's length whatever the
// exponent's size.
func canonicalNumber(n string) string {
	neg := strings.HasPrefix(n, "-")
	n = strings.TrimPrefix(n, "-")
	mantissa, exp, _ := strings.Cut(strings.ToLower(n), "e")
	whole, frac, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+frac, "0")
	trimmed := strings.TrimRight(digits, "0")
	if trimmed == "" {
		return "0"
	}
	adjust := int64(len(digits)-len(trimmed)) - int64(len(frac))
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	b.WriteString(trimmed)
	b.WriteByte('e')
	b.WriteString(addExponent(exp, adjust))
	return b.String()
}

// addExponent answers exp, a JSON exponent's text, plus adjust. Past 18
// digits it adds on the digit string: such an exponent's magnitude is at
// least 10^18, above any adjust a body can produce, so the sign stays.
func addExponent(exp string, adjust int64) string {
	neg := strings.HasPrefix(exp, "-")
	mag := strings.TrimLeft(strings.TrimLeft(exp, "+-"), "0")
	if len(mag) <= 18 {
		var e int64
		if mag != "" {
			e, _ = strconv.ParseInt(mag, 10, 64)
		}
		if neg {
			e = -e
		}
		return strconv.FormatInt(e+adjust, 10)
	}
	step := adjust
	if neg {
		step = -step
	}
	if step >= 0 {
		mag = addDigits(mag, uint64(step))
	} else {
		mag = subDigits(mag, uint64(-step))
	}
	if neg {
		return "-" + mag
	}
	return mag
}

// addDigits answers the decimal digit string d plus v.
func addDigits(d string, v uint64) string {
	out := []byte(d)
	for i := len(out) - 1; v > 0; i-- {
		if i < 0 {
			return strconv.FormatUint(v, 10) + string(out)
		}
		sum := uint64(out[i]-'0') + v%10
		v /= 10
		if sum >= 10 {
			sum -= 10
			v++
		}
		out[i] = "0123456789"[sum]
	}
	return string(out)
}

// subDigits answers the decimal digit string d less v, for d > v.
func subDigits(d string, v uint64) string {
	out := []byte(d)
	for i := len(out) - 1; v > 0; i-- {
		digit, take := int64(out[i]-'0'), int64(v%10)
		v /= 10
		if digit < take {
			digit += 10
			v++
		}
		out[i] = "0123456789"[digit-take]
	}
	return strings.TrimLeft(string(out), "0")
}
