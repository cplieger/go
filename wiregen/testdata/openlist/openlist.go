// Package openlist holds wire types with a list of values that may grow.
package openlist

// Why is an open enum: an answer may carry a value it does not list.
type Why string

// The values of Why.
const (
	WhyStopped Why = "stopped"
	WhyFailed  Why = "failed"
)

// Values lists Why's values.
func (Why) Values() []string { return []string{"stopped", "failed"} }

// Bytes bounds a value Why does not list too.
func (Why) Bytes() (lo, hi int) { return 1, 12 }

// Open says that Why's list may grow.
func (Why) Open() bool { return true }

// Run crosses both ways.
type Run struct {
	Why   Why            `json:"why"`
	Past  []Why          `json:"past"`
	Maybe *Why           `json:"maybe,omitempty"`
	Each  map[string]Why `json:"each"`
	Known Whys           `json:"known"`
}

// Whys is a set of one to three reasons, one more than Why lists.
type Whys []Why

// Set says that no reason stands twice.
func (Whys) Set() bool { return true }

// Count bounds the set.
func (Whys) Count() (lo, hi int) { return 1, 3 }

// Save is sent alone, and holds a type that an answer carries too.
type Save struct {
	Run Run `json:"run"`
}

// Asked is a query.
type Asked struct {
	Why Why `json:"why,omitempty"`
}
