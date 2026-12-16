// Package peer holds a type argument of a generic enum. Its import path's
// last element has a dot, which reflect spells %2e in a type's name, and
// no package the enums fixture registers imports it.
package peer

import "github.com/cplieger/go/wiregen/v3/testdata/enums"

// Peer is a type argument of enums.Code.
type Peer struct{}

// Holder carries a required Code[Peer].
type Holder struct {
	C enums.Code[Peer] `json:"c"`
}
