// Package enums provides fixtures for enums registered by type.
package enums

import (
	"errors"

	"github.com/cplieger/go/wiregen/v3/testdata/enums/owner"
)

// Level is a closed uint8 enum whose zero value has no wire name.
type Level uint8

const (
	// levelNone is the zero value, which MarshalText refuses, so it is no member.
	levelNone Level = iota
	LevelLow
	LevelHigh
	// LevelTop shares LevelHigh's value, so it adds no member.
	LevelTop = LevelHigh
)

// MarshalText implements encoding.TextMarshaler, failing on the zero value.
func (l Level) MarshalText() ([]byte, error) {
	switch l {
	case LevelLow:
		return []byte("low"), nil
	case LevelHigh:
		return []byte("high"), nil
	}
	return nil, errors.New("invalid level")
}

// Code is a generic string enum: each instantiation lists the same
// members.
type Code[T any] string

// The members of Code[int].
const (
	CodeA Code[int] = "a"
	CodeB Code[int] = "b"
)

// Values lists Code's members.
func (Code[T]) Values() []string { return []string{"a", "b"} }

// Coded carries a required Code[int].
type Coded struct {
	C Code[int] `json:"c"`
}

// Job carries a required Level.
type Job struct {
	Level Level `json:"level"`
}

// Member carries an enum declared in a package no registered type lives in.
type Member struct {
	Role owner.Role `json:"role"`
}

// Empty is a string enum whose Values lists nothing.
type Empty string

// Values lists no member.
func (Empty) Values() []string { return nil }

// Unlisted is a string enum with constants but no Values.
type Unlisted string

// UnlistedA is an Unlisted.
const UnlistedA Unlisted = "a"

// Twice is a string enum whose Values lists one member twice.
type Twice string

// Values lists "a" twice.
func (Twice) Values() []string { return []string{"a", "a"} }

// OnPointer is a string enum whose Values has a pointer receiver, which
// httpwire's binder does not call.
type OnPointer string

// Values lists OnPointer's member, on the pointer receiver.
func (*OnPointer) Values() []string { return []string{"a"} }

// Spare is a string enum with a member no constant names.
type Spare string

// SpareA is a Spare; "b" has no constant.
const SpareA Spare = "a"

// Values lists both members.
func (Spare) Values() []string { return []string{"b", "a"} }

// Clash has two constants that encode alike.
type Clash uint8

const (
	ClashOne Clash = iota + 1
	ClashTwo
)

// MarshalText implements encoding.TextMarshaler, naming both values "same".
func (Clash) MarshalText() ([]byte, error) { return []byte("same"), nil }

// Values lists Level's members.
func (Level) Values() []string { return []string{"low", "high"} }

// Values lists Clash's one wire name, which both constants encode as.
func (Clash) Values() []string { return []string{"same"} }

// Thing is a string enum sharing its name with the struct a.Thing.
type Thing string

// Values lists Thing's member.
func (Thing) Values() []string { return []string{"t"} }
