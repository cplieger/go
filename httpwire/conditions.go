package httpwire

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpwire/jsonshape"
)

// Conditions is embedded in the answer of status.get: what is wrong with the app now. C is
// the app's own type for its codes. Its Values lists them, as [health.Codes.Names] answers
// them, so the document does as well, and a page knows which words it needs. Its Open answers
// true, so a page from before a code was there still shows it, and Bytes bounds one. Derive
// refuses a row status.get in any other form, since a page finds it by its name in every app.
type Conditions[C ~string] struct {
	Conditions []Condition[C] `json:"conditions"`
}

// Condition is a [health.Condition] with the app's own type for its code.
type Condition[C ~string] struct {
	Since time.Time    `json:"since"`
	Seen  time.Time    `json:"seen,omitzero"`
	Facts health.Facts `json:"facts,omitempty"`
	Code  C            `json:"code"`
	ID    string       `json:"id"`
	Level health.Level `json:"level"`
}

func (Condition[C]) codeType() reflect.Type { return reflect.TypeFor[C]() }

// conditioned is a [Condition], whatever its codes.
type conditioned interface{ codeType() reflect.Type }

var _ conditioned = Condition[string]{}

// conditionCodes is the type of the codes in the member conditions of an answer of type t, as
// it is written, and false when that is no list of Condition: a JSON name on the embedded
// field, a member that hides it and a type that writes itself all give another form.
func conditionCodes(t reflect.Type) (codes reflect.Type, ok bool) {
	if t == nil || t.Kind() != reflect.Struct || jsonshape.CodecsOf(t).Write != jsonshape.CodecKind {
		return nil, false
	}
	m, ok := jsonMembers(t)["conditions"]
	if !ok || m.MayOmitOnWrite() || m.t.Kind() != reflect.Slice {
		return nil, false
	}
	c, ok := methodOf[conditioned](m.t.Elem())
	if !ok {
		return nil, false
	}
	return c.codeType(), true
}

// ConditionsOf is all in the form of the answer. ctx is that of the call. A code that C does
// not list goes out as it is, since a trouble nobody has words for is better than none, and
// is logged once.
func ConditionsOf[C ~string](ctx context.Context, all []health.Condition) Conditions[C] {
	out := Conditions[C]{Conditions: make([]Condition[C], len(all))}
	known, _ := methodOf[enumerated](reflect.TypeFor[C]())
	for i := range all {
		c := &all[i]
		out.Conditions[i] = Condition[C]{Code: C(c.Code), ID: c.ID, Level: c.Level, Since: c.Since, Seen: c.Seen, Facts: c.Facts}
		if known != nil && !slices.Contains(known.Values(), c.Code) {
			strangeCondition(ctx, c.Code)
		}
	}
	return out
}

func strangeCondition(ctx context.Context, code string) {
	s := scopeOf(ctx)
	if s == nil {
		return
	}
	if !isCode(code) || len(code) > maxCondition {
		code = "" // it can be any text
	}
	if _, before := s.api.strange.LoadOrStore(code, true); !before {
		s.api.log().ErrorContext(ctx, "httpwire.condition.code_unlisted", "detail", "A condition has a code that the app's type for codes does not list. It was sent as it is, so no page has words for it: add it to the health.Codes.", "row", s.ep.Name, "condition", code)
	}
}

// statusRow is the row that says what is wrong now, the same in every app.
const statusRow = "status.get"

// statusProblems holds the row status.get to its one form.
func statusProblems(ep *Endpoint) (out []string) {
	if ep.Name != statusRow {
		return nil
	}
	if ep.Method != http.MethodGet || ep.Path != "/status" {
		out = append(out, "it is GET /status in every app")
	}
	codes, ok := conditionCodes(ep.Response)
	switch {
	case !ok:
		out = append(out, "its Response embeds httpwire.Conditions, with no JSON name of its own and no other member conditions beside it")
	case !codesGrow(codes):
		out = append(out, "the type of its codes, "+codes.String()+", needs Values that list them, such as health.Codes.Names, an Open that answers true and Bytes of 1 to 64, so that an older page reads a new code, and no writing method of its own")
	}
	return out
}

// codesGrow says that an answer can carry each code there will ever be in the type codes.
func codesGrow(codes reflect.Type) bool {
	b, bounded := methodOf[byteBound](codes)
	if !bounded || !EnumOpen(codes) || !hasMethod[enumerated](codes) {
		return false
	}
	lo, hi := b.Bytes()
	return lo == 1 && hi == maxCondition && jsonshape.CodecsOf(codes).Write == jsonshape.CodecKind
}

// maxCondition is how many bytes the code of a condition has at most.
const maxCondition = 64

// strangeConditions refuses a code that is in no list, for a test: the document lets it pass,
// since a page has to. It also refuses null in the place of the list.
func strangeConditions(t reflect.Type, body []byte) (out []errcode.Field) {
	codes, ok := conditionCodes(t)
	if !ok {
		return nil
	}
	known, _ := methodOf[enumerated](codes)
	var got struct {
		Conditions []struct {
			Code string `json:"code"`
		} `json:"conditions"`
	}
	if known == nil || json.Unmarshal(body, &got) != nil {
		return nil
	}
	if got.Conditions == nil { // which ConditionsOf never answers
		return []errcode.Field{{Path: "conditions", Code: errcode.FieldMalformed}}
	}
	for i := range got.Conditions {
		if !slices.Contains(known.Values(), got.Conditions[i].Code) {
			out = append(out, errcode.Field{Path: "conditions[" + strconv.Itoa(i) + "].code", Code: errcode.FieldEnum})
		}
	}
	return out
}
