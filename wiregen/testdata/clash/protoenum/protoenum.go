// Package protoenum holds an enum named __proto__, apart from clash's type of
// that name.
package protoenum

import "reflect"

type __proto__ string

const (
	Low  __proto__ = "low"
	High __proto__ = "high"
)

// Values lists __proto__'s members.
func (__proto__) Values() []string { return []string{string(Low), string(High)} }

// Type is __proto__, which no other package can name.
var Type = reflect.TypeFor[__proto__]()
