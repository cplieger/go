package edges

import (
	"encoding/json"
	"errors"
)

// The selection fixtures pin encoding/json's member selection where a rule
// kept per subtree or per path would differ from it.

// TieLeafB, TieLeafC and TieLeafE each name x two embeds deep in
// TieAcrossSubtrees: three at one depth, so encoding/json drops x, though
// only TieSubtreeA's two meet inside one subtree.
type TieLeafB struct {
	X int32 `json:"x"`
}

type TieLeafC struct {
	X int32 `json:"x"`
}

type TieLeafE struct {
	X int32 `json:"x"`
}

type TieSubtreeA struct {
	TieLeafB
	TieLeafC
}

type TieSubtreeD struct {
	TieLeafE
}

type TieAcrossSubtrees struct {
	TieSubtreeA
	TieSubtreeD
	Y int32 `json:"y"`
}

// DeepDiamond reaches DeepDiamondC through two embeds at one depth, which
// drops C's own z, while encoding/json reads the struct C embeds once at the
// next depth, so its x stays a member.
type DeepDiamondD struct {
	X int32 `json:"x"`
}

type DeepDiamondC struct {
	DeepDiamondD
	Z int32 `json:"z"`
}

type DeepDiamondA struct {
	DeepDiamondC
}

type DeepDiamondB struct {
	DeepDiamondC
}

type DeepDiamond struct {
	DeepDiamondA
	DeepDiamondB
	ID int32 `json:"id"`
}

// TaggedPrivateEmbed names an unexported embedded struct by a tag, which
// makes it one member encoding/json writes and reads, not a flattened embed.
type TaggedPrivateEmbed struct {
	taggedPrivate `json:"inner"`
	K             int32 `json:"k"`
}

type taggedPrivate struct {
	N int32 `json:"n"`
}

// EmbedOption flattens a named struct field by the embed option, as the
// default Go 1.27 build reads it and classic encoding/json does not.
type EmbedOption struct {
	Child EmbedChild `json:",embed"`
	B     int32      `json:"b"`
}

type EmbedChild struct {
	A int32 `json:"a"`
}

// TextWord is a boolean with its own text form, which ",string" leaves to
// it.
type TextWord bool

func (w TextWord) MarshalText() ([]byte, error) {
	if w {
		return []byte("yes"), nil
	}
	return []byte("no"), nil
}

func (w *TextWord) UnmarshalText(b []byte) error {
	switch string(b) {
	case "yes", "no":
		*w = string(b) == "yes"
		return nil
	default:
		return errors.New("not yes or no")
	}
}

// ReadsText reads itself from text and writes itself as a plain string.
type ReadsText string

func (r *ReadsText) UnmarshalText(b []byte) error {
	*r = ReadsText(b)
	return nil
}

// TextWordPtr is a named pointer to a text-coded value.
type TextWordPtr *TextWord

// QuotedCodecs has ",string" fields whose types write their own form,
// which encoding/json leaves the option off.
type QuotedCodecs struct {
	Word TextWord    `json:"word,string"`
	Ptr  TextWordPtr `json:"ptr,string"`
}

// QuotedReads has a ",string" field encoding/json writes quoted and reads
// through its UnmarshalText.
type QuotedReads struct {
	Read ReadsText `json:"read,string"`
}

// EmbedChildPtr is a named pointer, which encoding/json does not flatten
// under the embed option.
type EmbedChildPtr *EmbedChild

// EmbedNamedPtr marks a named pointer field with the embed option.
type EmbedNamedPtr struct {
	Child EmbedChildPtr `json:",embed"`
}

// EmbedHidden marks a struct with no exported field with the embed option,
// which gives no member.
type EmbedHidden struct {
	Child HiddenChild `json:",embed"`
	B     int32       `json:"b"`
}

type HiddenChild struct {
	a int32
}

// QuotedNumber has ",string" fields encoding/json quotes.
type QuotedNumber struct {
	Num  json.Number `json:"num,string"`
	Flag bool        `json:"flag,string"`
}

// TaggedPrivatePtr tags an embedded pointer to an unexported struct, which
// encoding/json writes and cannot allocate to decode into.
type TaggedPrivatePtr struct {
	*taggedPrivate `json:"inner"`
}
