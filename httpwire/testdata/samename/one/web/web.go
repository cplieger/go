// Package web declares a type named like that of the package beside it, for the
// tests of how a message tells two such types apart.
package web

// Query is a row's Query.
type Query struct {
	Flag bool `json:"flag,omitempty"`
}
