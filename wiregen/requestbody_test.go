package wiregen_test

import (
	"maps"
	"reflect"
	"slices"
	"testing"
)

// TestRequestBodyKinds holds each request kind's requestBody to what
// httpwire's New requires (api.go requestBody): none on a row with neither
// Request nor RequestTypes; a required application/json body referencing
// the Request's component; a required body with one content entry per
// RequestTypes media type and the empty schema, since any bytes pass
// (client-contract "What wiregen writes", FW-20).
func TestRequestBodyKinds(t *testing.T) {
	d := derivedTable(t, withRowsNamed("notes.remove", "notes.save", "notes.attach", "covers.put"))
	doc := tableDoc(t, d)
	bytesBody := func(types ...string) map[string]any {
		content := map[string]any{}
		for _, ty := range types {
			content[ty] = map[string]any{"schema": map[string]any{}}
		}
		return map[string]any{"required": true, "content": content}
	}
	for _, c := range []struct {
		row  string
		want map[string]any // nil: no requestBody
	}{
		{row: "notes.remove"},
		{row: "notes.read"},
		{row: "notes.attach", want: bytesBody("image/png", "image/jpeg")},
		{row: "covers.put", want: bytesBody("image/webp")},
	} {
		t.Run(c.row, func(t *testing.T) {
			op := operationOf(doc, rowNamed(t, d, c.row))
			got, has := op["requestBody"]
			switch {
			case c.want == nil && has:
				t.Errorf("requestBody = %v, want none", got)
			case c.want != nil && !reflect.DeepEqual(got, c.want):
				t.Errorf("requestBody = %v, want %v", got, c.want)
			}
		})
	}
	t.Run("notes.save", func(t *testing.T) {
		rb := obj(operationOf(doc, rowNamed(t, d, "notes.save"))["requestBody"])
		content := obj(rb["content"])
		if rb["required"] != true || len(content) != 1 {
			t.Fatalf("requestBody = %v, want one required application/json entry", rb)
		}
		schema := deref(doc, obj(obj(content["application/json"])["schema"]))
		if props := obj(schema["properties"]); !slices.Equal(slices.Sorted(maps.Keys(props)), []string{"text"}) {
			t.Errorf("the JSON body's schema = %v, want NoteBody's members [text]", schema)
		}
	})
}
