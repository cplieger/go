// Package clash holds types named as a generated export, a decoder or a
// validator is, for the identifier-collision tests.
package clash

// ENDPOINTS takes the client module's row table name.
type ENDPOINTS struct {
	A string `json:"a"`
}

// EventFrame takes the events module's frame type name.
type EventFrame struct {
	A string `json:"a"`
}

// ENUM_VALUES takes the types module's enum listing name.
type ENUM_VALUES struct {
	A string `json:"a"`
}

// KINDS takes the client module's feed kinds name.
type KINDS struct {
	A string `json:"a"`
}

// decodeAddress takes the decoder name of a type named Address.
type decodeAddress struct {
	A string `json:"a"`
}

// asObject takes a validators module export's name.
type asObject struct {
	A string `json:"a"`
}

// decodeList_Peer takes the decoder name of generics.List[generics.Peer].
type decodeList_Peer struct {
	A string `json:"a"`
}

// __proto__ is a type whose name an object literal's key would turn into a
// prototype.
type __proto__ struct {
	At int32 `json:"at"`
}
