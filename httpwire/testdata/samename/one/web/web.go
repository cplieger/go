// Package web declares types named like those of the package beside it, for
// the tests of how a message tells two such types apart.
package web

// State is a text whose rule is refused: it lists no value.
type State string

func (State) Values() []string { return nil }

func (State) Bytes() (lo, hi int) { return 0, 8 }

// Query is a row's Query.
type Query struct {
	Flag bool `json:"flag,omitempty"`
}

// GoneError is an error an owner maps.
type GoneError struct{}

func (*GoneError) Error() string { return "gone" }
