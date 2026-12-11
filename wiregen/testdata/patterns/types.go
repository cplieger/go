// Package patterns provides fixtures for the fixed patterns wiregen writes
// and the Pattern method it refuses.
package patterns

// Shade is a string enum.
type Shade string

// The shades.
const (
	ShadeLight Shade = "light"
	ShadeDark  Shade = "dark"
)

// Quoted holds the ,string option on each kind it applies to.
type Quoted struct {
	Str   string  `json:"str,string"`
	Shade Shade   `json:"shade,string"`
	Num   float64 `json:"num,string"`
	Int   int64   `json:"int,string"`
	Uint  uint32  `json:"uint,string"`
	Bool  bool    `json:"bool,string"`
}

// Keyed holds a signed and an unsigned integer-keyed map.
type Keyed struct {
	Signed   map[int16]string `json:"signed"`
	Unsigned map[uint8]string `json:"unsigned"`
}

// Slug declares Pattern, a bound no binder checks.
type Slug string

// Pattern is a lowercase word.
func (Slug) Pattern() string { return "^[a-z]+$" }

// Slugs is a list of slugs.
type Slugs []Slug

// HasSlug reaches Slug through a field.
type HasSlug struct {
	Slug Slug `json:"slug"`
}

// HasSlugs reaches Slug through a slice element.
type HasSlugs struct {
	Slugs Slugs `json:"slugs"`
}

// HasSlugMap reaches Slug through a map value.
type HasSlugMap struct {
	BySlug map[string]Slug `json:"by_slug"`
}

// Tone is a string enum that declares Pattern.
type Tone string

// The tones.
const (
	ToneWarm Tone = "warm"
	ToneCool Tone = "cool"
)

// Pattern is a lowercase word.
func (Tone) Pattern() string { return "^[a-z]+$" }

// HasTone reaches Tone through a field.
type HasTone struct {
	Tone Tone `json:"tone"`
}

// Plain is a wire type beside Pattern methods nothing reaches.
type Plain struct {
	Name string `json:"name"`
}

// Unreached declares Pattern, and no wire type holds it.
type Unreached string

// Pattern is never read.
func (Unreached) Pattern() string { return "(a" }

// Values lists Tone's members.
func (Tone) Values() []string {
	return []string{string(ToneWarm), string(ToneCool)}
}

// Values lists Shade's members.
func (Shade) Values() []string {
	return []string{string(ShadeLight), string(ShadeDark)}
}
