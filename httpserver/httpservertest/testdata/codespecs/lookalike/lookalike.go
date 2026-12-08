// Package lookalike declares a Code named as errcode's but living at another
// package path, so the fixture can prove the check compares the path as well
// as the name.
package lookalike

// Code is a defined string type whose name matches errcode.Code.
type Code string

// Holder is a struct carrying one of them.
type Holder struct {
	Code Code
}
