package health_test

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/cplieger/go/process/health"
	"pgregory.net/rapid"
)

var unitsByKind = map[health.FactKind][]string{
	health.FactNumber:  {"_bytes", "_ms", "_count", "_ratio"},
	health.FactInstant: {"_at"},
	health.FactText:    {"_name", "_reason"},
}

func genFactSpec(rt *rapid.T) health.FactSpec {
	kind := rapid.SampledFrom([]health.FactKind{health.FactNumber, health.FactText, health.FactInstant}).Draw(rt, "kind")
	s := health.FactSpec{
		Name:     rapid.StringMatching(`[a-z][a-z0-9]{0,4}(_[a-z][a-z0-9]{0,2}){0,2}`).Draw(rt, "name") + rapid.SampledFrom(unitsByKind[kind]).Draw(rt, "unit"),
		Kind:     kind,
		Optional: rapid.Bool().Draw(rt, "optional"),
		Reading:  rapid.Bool().Draw(rt, "reading"),
		Meaning:  "m",
	}
	if kind == health.FactText && rapid.Bool().Draw(rt, "closed") {
		s.Values = rapid.SliceOfNDistinct(rapid.StringMatching(`[a-z]{1,6}`), 1, 3, rapid.ID[string]).Draw(rt, "values")
	}
	return s
}

func genCode(rt *rapid.T) health.Code {
	c := health.Code{
		Name:    "c",
		Level:   rapid.SampledFrom([]health.Level{health.LevelProblem, health.LevelWarning}).Draw(rt, "level"),
		Seen:    rapid.Bool().Draw(rt, "seen"),
		Facts:   rapid.SliceOfNDistinct(rapid.Custom(genFactSpec), 0, 5, func(s health.FactSpec) string { return s.Name }).Draw(rt, "facts"),
		Meaning: "m",
	}
	if rapid.Bool().Draw(rt, "subject") {
		c.Subject = "item"
	}
	return c
}

// conditionFor builds a condition of code from the code's spec alone.
func conditionFor(rt *rapid.T, code *health.Code) health.Condition {
	at := func(label string) time.Time {
		return time.Unix(rapid.Int64Range(1, 4_000_000_000).Draw(rt, label), rapid.Int64Range(0, 999_999_999).Draw(rt, label+" ns"))
	}
	c := health.Condition{Code: code.Name, Level: code.Level, Since: at("since").UTC().Truncate(time.Second)}
	if code.Subject != "" {
		c.ID = rapid.StringMatching(`[a-z0-9:_]{1,12}`).Draw(rt, "id")
	}
	if code.Seen && rapid.Bool().Draw(rt, "has seen") {
		c.Seen = at("seen").UTC().Truncate(time.Second)
	}
	for _, s := range code.Facts {
		if s.Optional && rapid.Bool().Draw(rt, s.Name+" absent") {
			continue
		}
		switch s.Kind {
		case health.FactNumber:
			c.Facts.SetNumber(s.Name, rapid.Float64Range(-1e15, 1e15).Draw(rt, s.Name))
		case health.FactInstant:
			c.Facts.SetInstant(s.Name, at(s.Name))
		case health.FactText:
			v := rapid.String().Draw(rt, s.Name)
			if len(s.Values) > 0 {
				v = rapid.SampledFrom(s.Values).Draw(rt, s.Name)
			}
			c.Facts.SetText(s.Name, health.Text(v))
		}
	}
	return c
}

// wrongKind is a raw value of a kind other than k.
func wrongKind(k health.FactKind) json.RawMessage {
	if k == health.FactNumber {
		return json.RawMessage(`"1"`)
	}
	return json.RawMessage(`1`)
}

// Check accepts every condition built from a valid code's spec and refuses
// each single mutation of one: another level, a required fact dropped, a
// present fact of another kind.
func TestCheckProperty(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		code := genCode(rt)
		codes := health.Codes{code}
		if err := codes.Validate(); err != nil {
			rt.Fatalf("the generated code is invalid: %v", err)
		}
		c := conditionFor(rt, &code)
		if err := codes.Check(c); err != nil {
			rt.Fatalf("Check() of a condition built from its spec = %v", err)
		}

		var required, present []health.FactSpec
		for _, s := range code.Facts {
			if !s.Optional {
				required = append(required, s)
			}
			if _, ok := c.Facts[s.Name]; ok {
				present = append(present, s)
			}
		}
		mutations := []string{"level"}
		if len(required) > 0 {
			mutations = append(mutations, "drop a required fact")
		}
		if len(present) > 0 {
			mutations = append(mutations, "wrong kind")
		}
		bad := c
		bad.Facts = maps.Clone(c.Facts)
		switch rapid.SampledFrom(mutations).Draw(rt, "mutation") {
		case "level":
			bad.Level = health.LevelProblem
			if code.Level == health.LevelProblem {
				bad.Level = health.LevelWarning
			}
		case "drop a required fact":
			delete(bad.Facts, rapid.SampledFrom(required).Draw(rt, "dropped").Name)
		case "wrong kind":
			s := rapid.SampledFrom(present).Draw(rt, "mistyped")
			bad.Facts[s.Name] = wrongKind(s.Kind)
		}
		if err := codes.Check(bad); err == nil {
			rt.Fatalf("Check() accepted the mutated condition %+v", bad)
		}
	})
}
