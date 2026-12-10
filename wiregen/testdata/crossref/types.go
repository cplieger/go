// Package crossref provides fixtures exercising slice/map element
// cross-reference resolution and recurring field-name doc scoping.
package crossref

import "github.com/cplieger/go/wiregen/v3/testdata/crossref/dep"

// _ forces dep into the loaded package graph as a transitive dependency, so
// the enum-discovery scoping test has a same-named (dep.Color) type to ignore.
var _ = dep.DepRed

// Item is a registered struct used as a slice and map element.
type Item struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Status is a registered enum used as a slice element.
type Status string

const (
	StatusOn  Status = "on"
	StatusOff Status = "off"
)

// Container exercises slice-of-struct, map-of-struct, and slice-of-enum fields,
// all of whose elements are registered types.
type Container struct {
	Items    []Item          `json:"items"`
	ByKey    map[string]Item `json:"by_key"`
	Statuses []Status        `json:"statuses"`
}

// Alpha has a path field with Alpha-specific documentation.
type Alpha struct {
	// AlphaPathDoc marks alpha.
	Path string `json:"path"`
}

// Beta has a path field with Beta-specific documentation.
type Beta struct {
	// BetaPathDoc marks beta.
	Path string `json:"path"`
}

// Color is a string enum with a const block — used to test enum-value
// auto-discovery from source (declared red, green, blue in that order).
type Color string

const (
	ColorRed   Color = "red"
	ColorGreen Color = "green"
	ColorBlue  Color = "blue"
)

// Palette references Color so the engine loads + resolves the enum.
type Palette struct {
	Primary Color `json:"primary"`
}

// Wrapped promotes dep.Base's documented field.
type Wrapped struct {
	dep.Base
	ID string `json:"id"`
}

// Values lists Color's members.
func (Color) Values() []string {
	return []string{string(ColorRed), string(ColorGreen), string(ColorBlue)}
}

// Values lists Status's members.
func (Status) Values() []string {
	return []string{string(StatusOn), string(StatusOff)}
}
