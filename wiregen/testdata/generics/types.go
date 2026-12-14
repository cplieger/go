// Package generics provides generic type fixtures for wiregen's
// instantiation tests.
package generics

import (
	"encoding/json"
	"reflect"

	"github.com/cplieger/go/wiregen/v3/testdata/generics/other"
)

// Peer is a struct a test registers and passes as a type argument.
type Peer struct {
	Name string `json:"name"`
	ID   int32  `json:"id"`
}

// List is a cursor page of T.
type List[T any] struct {
	Next  string `json:"next,omitempty"`
	Items []T    `json:"items"`
}

// Pair holds a key and a value of two type parameters.
type Pair[K, V any] struct {
	Key K `json:"key"`
	Val V `json:"val"`
}

// Tree reaches its own instance.
type Tree[T any] struct {
	Kids  []Tree[T] `json:"kids"`
	Value T         `json:"value"`
}

// Page embeds an instantiation beside a field of its own.
type Page struct {
	List[Peer]
	Total int32 `json:"total"`
}

// Holder carries instantiations as fields.
type Holder struct {
	Peers  List[Peer]  `json:"peers"`
	Counts List[int16] `json:"counts"`
}

// HasUnregistered carries an instantiation a test does not register.
type HasUnregistered struct {
	Names List[string] `json:"names"`
}

// HasPeerList carries List[Peer] alone, for a test that registers its
// derived name's namesake List_Peer instead.
type HasPeerList struct {
	Peers List[Peer] `json:"peers"`
}

// HasOtherPeers carries a List whose argument is another package's Peer.
type HasOtherPeers struct {
	Peers List[other.Peer] `json:"peers"`
}

// ListAlias is a generic alias of List.
type ListAlias[T any] = List[T]

// Dir has a request schema apart from its response one: a nil map is
// written omitted but may be read as null.
type Dir[T any] struct {
	M map[string]T `json:"m,omitempty"`
}

// Dir_PeerInput is spelled as Dir[Peer]'s request component.
type Dir_PeerInput struct {
	Z int32 `json:"z"`
}

// Aliased carries instantiations whose argument is a predeclared alias.
type Aliased struct {
	Bytes List[byte] `json:"bytes"`
	Runes List[rune] `json:"runes"`
}

// List_Peer is spelled as List[Peer]'s derived name.
type List_Peer struct {
	X int32 `json:"x"`
}

// Maß has a name outside OpenAPI's component-name set.
type Maß struct {
	N int32 `json:"n"`
}

// Unregistered is a struct no test registers.
type Unregistered struct {
	A int32 `json:"a"`
}

// Command is a union whose payload a test types with an instantiation.
type Command struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// A, A_B, B_C and C make Pair[A_B, C] and Pair[A, B_C] derive one name.
type (
	A   struct{}
	A_B struct{}
	B_C struct{}
	C   struct{}
)

// Status is a string enum a test passes as a type argument.
type Status string

// Status values.
const (
	StatusUp   Status = "up"
	StatusDown Status = "down"
)

// Num constrains its type parameter to a number.
type Num[T int | float64] struct {
	V T `json:"v"`
}

// Pair_bool_bool is an enum spelled as Pair[bool, bool]'s derived name.
type Pair_bool_bool string

// PairBoolBoolX is Pair_bool_bool's one value.
const PairBoolBoolX Pair_bool_bool = "x"

// Slot holds a T encoding/json always writes, as null when nil, beside
// one omitempty drops, under a kind its const tag pins.
type Slot[T any] struct {
	Val  *T     `json:"val"`
	Opt  *T     `json:"opt,omitempty"`
	Kind string `json:"kind" wiregen:"const=slot"`
}

// Values lists Status's members.
func (Status) Values() []string {
	return []string{string(StatusUp), string(StatusDown)}
}

// Values lists Pair_bool_bool's members.
func (Pair_bool_bool) Values() []string {
	return []string{string(PairBoolBoolX)}
}

// Keyed is a generic union tagged by its key.
type Keyed[K ~string, V any] struct {
	Key K `json:"key"`
	Val V `json:"val"`
}

type keyedVal[V any] struct {
	Val V `json:"val"`
}

// Cases names Keyed's one case.
func (Keyed[K, V]) Cases() (string, map[string]reflect.Type) {
	return "key", map[string]reflect.Type{"peer": reflect.TypeFor[keyedVal[V]]()}
}

type commandPage struct {
	Payload *List[Peer] `json:"payload,omitempty"`
}

// Cases names Command's one case, whose payload is a List[Peer].
func (Command) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"page": reflect.TypeFor[commandPage]()}
}
