package unions

import (
	"encoding/json"
	"reflect"
)

// Each union's Cases names, per tag value, the struct whose members that
// case takes besides the tag, as httpwire's binder reads it.

type timingIdentity struct{}

type timingShift struct {
	Ms *int32 `json:"ms,omitempty"`
}

type timingLinear struct {
	Scale    *float64 `json:"scale,omitempty"`
	OffsetMs *int32   `json:"offset_ms,omitempty"`
}

// Cases names Timing's cases.
func (Timing) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{
		"identity": reflect.TypeFor[timingIdentity](),
		"shift":    reflect.TypeFor[timingShift](),
		"linear":   reflect.TypeFor[timingLinear](),
	}
}

type shapeCircle struct {
	Radius float64  `json:"radius,omitempty"`
	Tags   []string `json:"tags"`
}

type shapeSquare struct {
	Side float64  `json:"side,omitempty"`
	Tags []string `json:"tags"`
}

// Cases names Shape's cases.
func (Shape) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"circle": reflect.TypeFor[shapeCircle](), "square": reflect.TypeFor[shapeSquare]()}
}

type treeLeaf struct {
	Value int32 `json:"value,omitempty"`
}

type treeNode struct {
	Children []Tree `json:"children,omitempty"`
}

// Cases names Tree's cases.
func (Tree) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"leaf": reflect.TypeFor[treeLeaf](), "node": reflect.TypeFor[treeNode]()}
}

type protoA struct {
	N int32 `json:"n,omitempty"`
}

// Cases names ProtoTag's cases.
func (ProtoTag) Cases() (string, map[string]reflect.Type) {
	return "__proto__", map[string]reflect.Type{"a": reflect.TypeFor[protoA](), "b": reflect.TypeFor[struct{}]()}
}

type commandCreate struct {
	Payload *CreateChat `json:"payload,omitempty"`
}

type commandRename struct {
	ChatID  string  `json:"chat_id,omitempty"`
	Payload *Rename `json:"payload,omitempty"`
}

type commandClose struct {
	ChatID string `json:"chat_id,omitempty"`
}

// Cases names Command's cases: create and rename carry a typed payload.
func (Command) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{
		"create": reflect.TypeFor[commandCreate](),
		"rename": reflect.TypeFor[commandRename](),
		"close":  reflect.TypeFor[commandClose](),
	}
}

type checkedError struct {
	Failure string          `json:"failure"`
	Detail  json.RawMessage `json:"detail"`
}

type checkedStored struct {
	Stored *Stored `json:"stored,omitempty"`
}

type checkedStoredRequired struct {
	Stored Stored `json:"stored"`
}

// Cases names Checked's cases: error, gone and updated require their
// members, and unchanged leaves stored optional.
func (Checked) Cases() (string, map[string]reflect.Type) {
	required := reflect.TypeFor[checkedStoredRequired]()
	return "state", map[string]reflect.Type{"error": reflect.TypeFor[checkedError](), "gone": required, "unchanged": reflect.TypeFor[checkedStored](), "updated": required}
}

type chainBranch struct {
	Next Chain `json:"next"`
}

type chainLeaf struct {
	Value int32 `json:"value,omitempty"`
}

// Cases names Chain's cases.
func (Chain) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"branch": reflect.TypeFor[chainBranch](), "leaf": reflect.TypeFor[chainLeaf]()}
}

type loopCase struct {
	Link *Link `json:"link,omitempty"`
}

type loopRequired struct {
	Link Link `json:"link"`
}

// Cases names Loop's cases: a requires its way back through Link.
func (Loop) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"a": reflect.TypeFor[loopRequired](), "b": reflect.TypeFor[loopCase]()}
}

type labeledCase struct {
	Name string `json:"name"`
}

// Cases names Labeled's cases.
func (Labeled) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[labeledCase](), "b": reflect.TypeFor[labeledCase]()}
}

type parcelCase struct {
	Data   []byte   `json:"data,omitempty"`
	Tags   []string `json:"tags,omitempty"`
	Labels Labels   `json:"labels,omitempty"`
}

type parcelFull struct {
	Data   []byte   `json:"data"`
	Tags   []string `json:"tags"`
	Labels Labels   `json:"labels"`
}

// Cases names Parcel's cases: full requires every member.
func (Parcel) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"empty": reflect.TypeFor[parcelCase](), "full": reflect.TypeFor[parcelFull]()}
}

type createPayload struct {
	Payload *CreateChat `json:"payload,omitempty"`
}

// Cases names RequiredPayload's one case.
func (RequiredPayload) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"create": reflect.TypeFor[createPayload]()}
}

// Cases names OmitZeroPayload's one case.
func (OmitZeroPayload) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"create": reflect.TypeFor[createPayload]()}
}

// Cases names PtrPayload's one case.
func (PtrPayload) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"create": reflect.TypeFor[createPayload]()}
}

// Cases names OmitEmptyPayload's one case.
func (OmitEmptyPayload) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"create": reflect.TypeFor[createPayload]()}
}

type nestedRename struct {
	ChatID  string  `json:"chat_id,omitempty"`
	Payload *Nested `json:"payload,omitempty"`
}

// Cases names NestedCommand's cases.
func (NestedCommand) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{
		"create": reflect.TypeFor[commandCreate](),
		"rename": reflect.TypeFor[nestedRename](),
		"close":  reflect.TypeFor[commandClose](),
	}
}

type batchCreate struct {
	Payload *Batch `json:"payload,omitempty"`
}

// Cases names BatchCommand's cases.
func (BatchCommand) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{
		"create": reflect.TypeFor[batchCreate](),
		"rename": reflect.TypeFor[commandRename](),
		"close":  reflect.TypeFor[commandClose](),
	}
}

type customCreate struct {
	Payload *Custom `json:"payload,omitempty"`
}

// Cases names CustomCommand's cases.
func (CustomCommand) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{
		"create": reflect.TypeFor[customCreate](),
		"rename": reflect.TypeFor[commandRename](),
		"close":  reflect.TypeFor[commandClose](),
	}
}

type retaggedX struct {
	A string `json:"a"`
}

// Cases names b as Retagged's tag.
func (Retagged) Cases() (string, map[string]reflect.Type) {
	return "b", map[string]reflect.Type{"x": reflect.TypeFor[retaggedX]()}
}

// Cases names a string as BadCase's case.
func (BadCase) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"x": reflect.TypeFor[string]()}
}

type presenceRequired struct {
	Name string  `json:"name"`
	Note *string `json:"note,omitempty"`
}

type presencePointer struct {
	Name string `json:"name,omitempty"`
	Note string `json:"note,omitempty"`
}

type presenceSame struct {
	Name string  `json:"name,omitempty"`
	Note *string `json:"note,omitempty"`
}

// Cases names Presence's cases: a's name is required where Presence's is
// optional.
func (Presence) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[presenceRequired](), "c": reflect.TypeFor[presenceSame]()}
}

type presenceStruct struct {
	When Stamp `json:"when,omitempty"`
}

// Cases names PresenceStruct's case: a's when is required, since
// omitempty leaves no struct out.
func (PresenceStruct) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[presenceStruct]()}
}

type presenceQuoted struct {
	N int32 `json:"n,omitempty"`
}

// Cases names PresenceQuoted's case: a's n is unquoted.
func (PresenceQuoted) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[presenceQuoted]()}
}

// Cases names PresencePointer's cases: b's note is no pointer.
func (PresencePointer) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"b": reflect.TypeFor[presencePointer](), "c": reflect.TypeFor[presenceSame]()}
}

type selfCase struct {
	*selfCase
	N int32 `json:"n,omitempty"`
}

// Cases names Selfish's one case, whose struct embeds itself.
func (Selfish) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[selfCase]()}
}

type requiredCreate struct {
	Payload CreateChat `json:"payload"`
}

// Cases names RequiredCommand's cases: create requires its payload.
func (RequiredCommand) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{
		"create": reflect.TypeFor[requiredCreate](),
		"rename": reflect.TypeFor[commandRename](),
		"close":  reflect.TypeFor[commandClose](),
	}
}

type loopBothCase struct {
	Link LinkBoth `json:"link"`
}

// Cases names LoopBoth's cases, each requiring its way back.
func (LoopBoth) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"a": reflect.TypeFor[loopBothCase](), "b": reflect.TypeFor[loopBothCase]()}
}

type lookupID struct {
	ID LookupKey `json:"id,omitempty"`
}

type lookupName struct {
	Name LookupKey `json:"name,omitempty"`
}

// Cases names Lookup's cases.
func (Lookup) Cases() (string, map[string]reflect.Type) {
	return "by", map[string]reflect.Type{"id": reflect.TypeFor[lookupID](), "name": reflect.TypeFor[lookupName]()}
}

type pointerLoopCase struct {
	Loop SelfPointer `json:"loop,omitempty"`
}

// Cases names PointerLoop's one case, whose member points to itself.
func (PointerLoop) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[pointerLoopCase]()}
}
