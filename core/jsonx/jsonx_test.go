package jsonx

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
)

func TestUnmarshal(t *testing.T) {
	type doc struct {
		Name string
		List []struct{ A int }
	}
	tests := []struct {
		name, text string
		most       int
		opts       []json.Options
		ok         bool
		is         error
	}{
		{name: "fine", text: `{"name": "x", "list": [{"a": 1}, {"a": 2}]}`, most: 12, ok: true},
		{name: "one value too many", text: `{"name": "x", "list": [{"a": 1}, {"a": 2}]}`, most: 10, is: ErrTooMany},
		{name: "many small ones", text: `{"list": [` + strings.Repeat("{},", 1000) + `{}]}`, most: 1000, is: ErrTooMany},
		{name: "a name twice", text: `{"name": "x", "name": "y"}`, most: 9, is: jsontext.ErrDuplicateName},
		{name: "two documents", text: `{} {}`, most: 9},
		{name: "cut off", text: `{"name": "x"`, most: 9},
		{name: "broken text", text: "{\"name\": \"\xff\"}", most: 9},
		{name: "nothing", text: ``, most: 9},
		{name: "an unknown name", text: `{"other": 1}`, most: 9, ok: true},
		{name: "an unknown name, strict", text: `{"other": 1}`, most: 9, opts: []json.Options{json.RejectUnknownMembers(true)}, is: json.ErrUnknownName},
		{name: "deep", text: strings.Repeat("[", 20000), most: 1 << 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var d doc
			err := Unmarshal([]byte(tt.text), &d, tt.most, tt.opts...)
			if (err == nil) != tt.ok || tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("Unmarshal = %v, want fine %v, %v", err, tt.ok, tt.is)
			}
		})
	}
}

func TestInt(t *testing.T) {
	for _, tt := range []struct {
		text string
		want int64
		ok   bool
	}{
		{`12`, 12, true},
		{`"12"`, 12, true},
		{`-3`, -3, true},
		{`""`, 0, true},
		{`null`, 0, true},
		{`9223372036854775807`, 1<<63 - 1, true},
		{`9223372036854775808`, 0, false},
		{`1.5`, 0, false},
		{`12.0`, 12, true},
		{`"1e3"`, 1000, true},
		{`1e300`, 0, false},
		{`" 12"`, 0, false},
		{`"twelve"`, 0, false},
		{`true`, 0, false},
		{`{"a": 1}`, 0, false},
		{`[1]`, 0, false},
	} {
		v := struct {
			I Int
			L LooseInt
		}{7, 7}
		if err := json.Unmarshal([]byte(`{"L": `+tt.text+`}`), &v); err != nil || int64(v.L) != tt.want {
			t.Errorf("LooseInt of %s = %d, %v; want %d", tt.text, v.L, err, tt.want)
		}
		if err := json.Unmarshal([]byte(`{"I": `+tt.text+`}`), &v); (err == nil) != tt.ok || int64(v.I) != tt.want {
			t.Errorf("Int of %s = %d, %v; want %d, fine %v", tt.text, v.I, err, tt.want, tt.ok)
		}
	}
}

func BenchmarkUnmarshal(b *testing.B) {
	text := []byte(`[` + strings.Repeat(`{"name": "a title of usual length", "a": 12},`, 1000) + `{}]`)
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		var v []struct {
			Name string
			A    int
		}
		if err := Unmarshal(text, &v, 1<<20); err != nil {
			b.Fatal(err)
		}
	}
}
