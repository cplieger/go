// Package spelling holds wire types whose field names break the one spelling
// a table takes, beside names that keep it.
package spelling

import (
	"encoding/json"
	"reflect"
)

// Key is an item's path value.
type Key string

// Bytes bounds a key.
func (Key) Bytes() (lo, hi int) { return 1, 16 }

// Params misspells its placeholder.
type Params struct {
	Item Key `json:"itemID"`
}

// Query misspells one of its two fields.
type Query struct {
	PerPage int32 `json:"perPage,omitempty"`
	After   Key   `json:"after,omitempty"`
}

// Paged is embedded, so its member is a member of what embeds it.
type Paged struct {
	NextPage string `json:"nextPage"`
}

// Part is reached through a list alone.
type Part struct {
	Kind string `json:"part-kind"`
}

// Body is a request with a wrong name at each depth. The keys of Labels are
// what a sender makes them.
type Body struct {
	Labels  map[string]string `json:"labels"`
	Command Command           `json:"command"`
	Paged
	Parts []Part `json:"parts"`
}

// Command is a union with a wrong tag and a wrong member of one case.
type Command struct {
	Type    string `json:"cmdType"`
	NewName string `json:"newName,omitempty"`
}

// Rename is Command's one case.
type Rename struct {
	NewName string `json:"newName,omitempty"`
}

// Cases are Command's.
func (Command) Cases() (tag string, cases map[string]reflect.Type) {
	return "cmdType", map[string]reflect.Type{"rename": reflect.TypeFor[Rename]()}
}

// Names is an answer with one field for each way to break the rule, then
// the edges that keep it.
type Names struct {
	Camel      string `json:"userID"`
	Pascal     string `json:"DisplayName"`
	Short      string `json:"HTTPPort"`
	Plural     string `json:"userIDs"`
	PluralMid  string `json:"userIDsList"`
	ServerName string `json:"HTTPServer"`
	Digit      string `json:"sha256Sum"`
	Hyphen     string `json:"sort-by"`
	Dot        string `json:"a.b"`
	Double     string `json:"a__b"`
	Leading    string `json:"_a"`
	Trailing   string `json:"b_"`
	DigitFirst string `json:"2fa"`
	Accent     string `json:"größe"`
	Untagged   string
	Letter     string `json:"x"`
	Digits     string `json:"sha256_2b_64"`
	Hidden     string `json:"-"`
	SignIn     SignIn `json:"sign_in"`
}

// Passkey has the names that a browser gives it, and says so.
type Passkey struct {
	RawID    string          `json:"rawId"`
	Response PasskeyResponse `json:"response"`
}

// ForeignNames names the standard.
func (Passkey) ForeignNames() string { return "WebAuthn Level 3, section 5.1.8" }

// PasskeyResponse has such names too, and does not say so.
type PasskeyResponse struct {
	ClientData string `json:"clientDataJSON"`
}

// SignIn embeds a type with the names of a standard beside a name of its own.
type SignIn struct {
	Passkey
	KeepMe bool `json:"keepMe"`
}

// Answer is a union with the names of a standard.
type Answer struct {
	Kind  string          `json:"kind"`
	RawID json.RawMessage `json:"rawId,omitempty"`
}

// ForeignNames names the standard.
func (Answer) ForeignNames() string { return "WebAuthn Level 3, section 5.1.8" }

// Made is Answer's one case, whose field comes from a type it embeds.
type Made struct{ MadeBody }

// MadeBody says nothing of its names, since the union has them.
type MadeBody struct {
	RawID Key `json:"rawId"`
}

// Cases are Answer's.
func (Answer) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"made": reflect.TypeFor[Made]()}
}
