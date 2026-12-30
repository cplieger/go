// Package maps provides named map fixtures for wiregen's map type tests.
package maps

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
)

// Settings is an open settings patch: any key, each value raw JSON.
type Settings map[string]json.RawMessage

// Labels names each item by its key.
type Labels map[string]Item

// Item is one labelled item.
type Item struct {
	Name string `json:"name"`
}

// Holder carries a registered map type as a field, written always and
// omitted when empty.
type Holder struct {
	Labels Labels `json:"labels"`
	Extra  Labels `json:"extra,omitempty"`
}

// Ranked is keyed by an integer, which encoding/json writes as its decimal
// text.
type Ranked map[int]string

// Custom writes itself through its own MarshalJSON.
type Custom map[string]string

// MarshalJSON writes the map sorted, as encoding/json would.
func (c Custom) MarshalJSON() ([]byte, error) { return json.Marshal(map[string]string(c)) }

// Union is a map a union cannot be tagged by.
type Union map[string]string

// Tree reaches itself: each value is another tree.
type Tree map[string]Tree

// Left and Right reach each other.
type (
	Left  map[string]Right
	Right map[string]Left
)

// Node reaches itself through the registered map Kids.
type Node struct {
	Kids Kids `json:"kids"`
}

// Kids maps a name to a child node.
type Kids map[string]Node

// Lists maps a name to a list of strings.
type Lists map[string][]string

// Loop reaches itself and is not registered, so a field of it is planned
// inline.
type Loop map[string]Loop

// HasLoop carries the unregistered Loop.
type HasLoop struct {
	Loop Loop `json:"loop"`
}

// Alias is an alias of a map type, not a defined one.
type Alias = map[string]string

// Counted declares a Count bound, which bounds slices only.
type Counted map[string]string

// Count bounds Counted's entries, which wiregen refuses for a map.
func (Counted) Count() (lo, hi int) { return 1, 3 }

// ItemAlias is an alias of a struct, not a defined type.
type ItemAlias = Item

// Word is a string type, neither a struct nor a map.
type Word string

// Key writes non-decimal text, which encoding/json cannot read back without
// UnmarshalText.
type Key int

// MarshalText writes the key as k and its digits.
func (k Key) MarshalText() ([]byte, error) { return []byte("k" + strconv.Itoa(int(k))), nil }

// Keyed is keyed by Key.
type Keyed map[Key]string

// Opt has a field a request may omit, so its request form differs.
type Opt struct {
	N *int32 `json:"n"`
}

// Opts maps a name to an Opt.
type Opts map[string]Opt

// G is a generic map; G[G[int]] nests two instances, not a cycle.
type G[T any] map[string]T

// GL is a generic slice; GL[GL[string]] nests two instances.
type GL[T any] []T

// Nested carries the nested instances.
type Nested struct {
	Maps   G[G[int16]]    `json:"maps"`
	Slices GL[GL[string]] `json:"slices"`
}

// GLoop is a generic map that reaches its own instance.
type GLoop[T any] map[string]GLoop[T]

// HasGLoop carries a GLoop.
type HasGLoop struct {
	Loop GLoop[int16] `json:"loop"`
}

// SL is a slice that reaches itself.
type SL []SL

// HasSL carries an SL.
type HasSL struct {
	SL SL `json:"sl"`
}

// Slug is a short word.
type Slug string

// Bytes bounds a slug.
func (Slug) Bytes() (lo, hi int) { return 0, 64 }

// Slugs maps a name to a slug.
type Slugs map[string]Slug

// PtrID has its text methods on the pointer, so encoding/json writes a map
// key of it as a decimal and reads it back through UnmarshalText.
type PtrID int

// MarshalText writes the ID with a prefix; a map key never calls it.
func (p *PtrID) MarshalText() ([]byte, error) { return []byte("id" + strconv.Itoa(int(*p))), nil }

// UnmarshalText reads the prefixed form only.
func (p *PtrID) UnmarshalText(b []byte) error {
	s, ok := strings.CutPrefix(string(b), "id")
	if !ok {
		return errors.New("want an id prefix")
	}
	n, err := strconv.Atoi(s)
	*p = PtrID(n)
	return err
}

// ByPtrID is keyed by PtrID.
type ByPtrID map[PtrID]string

// Prefixed is a string key with a text form: encoding/json writes the raw
// string, not MarshalText's form, and reads it back through UnmarshalText.
type Prefixed string

// MarshalText writes the key with a p: prefix.
func (p Prefixed) MarshalText() ([]byte, error) { return []byte("p:" + string(p)), nil }

// UnmarshalText reads a key that starts with p:.
func (p *Prefixed) UnmarshalText(b []byte) error {
	s, ok := strings.CutPrefix(string(b), "p:")
	if !ok {
		return errors.New("no p: prefix")
	}
	*p = Prefixed(s)
	return nil
}

// ByPrefixed is keyed by Prefixed.
type ByPrefixed map[Prefixed]string

// TextMap is written as an object but read only from a JSON string, through
// its pointer UnmarshalText.
type TextMap map[string]string

// UnmarshalText reads a comma-separated k=v list.
func (m *TextMap) UnmarshalText(b []byte) error {
	*m = TextMap{}
	for pair := range strings.SplitSeq(string(b), ",") {
		k, v, _ := strings.Cut(pair, "=")
		(*m)[k] = v
	}
	return nil
}

// Level is written as a number but read only from a JSON string, through
// its pointer UnmarshalText.
type Level int

// UnmarshalText reads a level's decimal text.
func (l *Level) UnmarshalText(b []byte) error {
	n, err := strconv.Atoi(string(b))
	*l = Level(n)
	return err
}

// HasLevel carries a Level.
type HasLevel struct {
	Level Level `json:"level"`
}

// Tag is a string read through its pointer UnmarshalText.
type Tag string

// UnmarshalText reads the tag as written.
func (t *Tag) UnmarshalText(b []byte) error { *t = Tag(b); return nil }

// Coded is an int read through its pointer UnmarshalJSON, which wins over
// UnmarshalText, so a request refuses it: encoding/json writes its
// decimal, which that method need not read.
type Coded int32

// UnmarshalText is never called: UnmarshalJSON wins.
func (c *Coded) UnmarshalText([]byte) error { return errors.New("not text") }

// UnmarshalJSON reads the decimal encoding/json writes.
func (c *Coded) UnmarshalJSON(b []byte) error {
	n, err := strconv.Atoi(string(b))
	*c = Coded(n)
	return err
}

// Accepted carries the text decoders a request accepts: a string key read
// through UnmarshalText is its string on both sides, and a decimal key's
// JSON methods never carry it.
type Accepted struct {
	Tag      Tag                 `json:"tag"`
	ByTag    map[Tag]string      `json:"by_tag"`
	ByPrefix map[Prefixed]string `json:"by_prefix"`
	ByRank   map[Rank]string     `json:"by_rank"`
}

// Rank is an integer with its own JSON form and a Range. A map key of it
// ignores the JSON form, since encoding/json carries a key by its kind: its
// names are its decimal, held to the Range.
type Rank int

// MarshalJSON writes the rank as a number.
func (r Rank) MarshalJSON() ([]byte, error) { return json.Marshal(int(r)) }

// UnmarshalJSON reads the rank as a number.
func (r *Rank) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, (*int)(r)) }

// Range bounds a rank.
func (Rank) Range() (lo, hi int64) { return 1, 9 }

// ByPointer is keyed by a pointer, which encoding/json reads as a new
// address for each name.
type ByPointer map[*Item]string

// ByAny is keyed by an interface.
type ByAny map[any]string

// Flag is a bool written and read as its text; as a map key its kind
// refuses it first.
type Flag bool

// MarshalText writes the flag.
func (f Flag) MarshalText() ([]byte, error) { return []byte(strconv.FormatBool(bool(f))), nil }

// UnmarshalText reads the flag.
func (f *Flag) UnmarshalText(b []byte) error {
	v, err := strconv.ParseBool(string(b))
	*f = Flag(v)
	return err
}

// ByFlag is keyed by Flag.
type ByFlag map[Flag]string

// Boxed holds an interface, so a name may read as a key Go cannot
// compare.
type Boxed struct{ V any }

// MarshalText writes the box's one form.
func (Boxed) MarshalText() ([]byte, error) { return []byte("b"), nil }

// UnmarshalText reads the name into the box.
func (b *Boxed) UnmarshalText(t []byte) error { b.V = string(t); return nil }

// ByBoxed is keyed by Boxed.
type ByBoxed map[Boxed]string

// HasCoded carries a Coded.
type HasCoded struct {
	Coded Coded `json:"coded"`
}

// Blob is written as base64 text and read through its pointer UnmarshalText,
// which need not read base64.
type Blob []byte

// UnmarshalText keeps the text as written.
func (b *Blob) UnmarshalText(t []byte) error { *b = append((*b)[:0], t...); return nil }

// HasBlob carries a Blob.
type HasBlob struct {
	Blob Blob `json:"blob"`
}

// Coin is written through MarshalText and read through its pointer
// UnmarshalText, so it is refused for its marshaler alone.
type Coin struct {
	Cents int `json:"cents"`
}

// MarshalText writes the cents.
func (c Coin) MarshalText() ([]byte, error) { return []byte(strconv.Itoa(c.Cents)), nil }

// UnmarshalText reads the cents.
func (c *Coin) UnmarshalText(b []byte) error {
	n, err := strconv.Atoi(string(b))
	c.Cents = n
	return err
}

// HasTextMap carries a registered TextMap.
type HasTextMap struct {
	M TextMap `json:"m"`
}

// Command is a union whose create payload is a Labels.
type Command struct {
	Type string `json:"type"`
	// Payload is the command's argument, typed by its case.
	Payload json.RawMessage `json:"payload,omitempty"`
}

type commandCreate struct {
	Payload Labels `json:"payload,omitempty"`
}

// Cases names Command's one case.
func (Command) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"create": reflect.TypeFor[commandCreate]()}
}

// Appended is a map key written through AppendText alone, as "a" and its
// digits, which only an UnmarshalText could read back.
type Appended int

// AppendText writes the key as a and its digits.
func (a Appended) AppendText(b []byte) ([]byte, error) {
	return append(b, "a"+strconv.Itoa(int(a))...), nil
}

// ByAppended is keyed by Appended.
type ByAppended map[Appended]string

// Tiny is an int8 key whose Range passes int8's.
type Tiny int8

// Range bounds a Tiny past int8's range.
func (Tiny) Range() (lo, hi int64) { return 1, 1000 }

// ByTiny is keyed by a Tiny.
type ByTiny map[Tiny]string
