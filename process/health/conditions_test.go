package health_test

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/process/health"
)

// testCodes holds one code of each shape: no subject with number facts, a
// subject with seen, a closed text fact and an optional instant, and no facts.
var testCodes = health.Codes{
	{
		Name: "store_full", Level: health.LevelProblem, Urgent: true,
		Facts: []health.FactSpec{
			{Name: "in_use_bytes", Kind: health.FactNumber, Reading: true, Meaning: "Bytes the store holds."},
			{Name: "max_bytes", Kind: health.FactNumber, Meaning: "The store's ceiling."},
		},
		Meaning: "The store refuses to grow.",
	},
	{
		Name: "connection_failing", Subject: "connection", Level: health.LevelWarning, Seen: true,
		Facts: []health.FactSpec{
			{Name: "reason", Kind: health.FactText, Values: []string{"timeout", "refused"}, Meaning: "Why the call failed."},
			{Name: "last_ok_at", Kind: health.FactInstant, Optional: true, Meaning: "The last call that passed."},
		},
		Meaning: "Calls to the connection fail.",
	},
	{Name: "export_failed", Level: health.LevelWarning, Meaning: "The newest export failed."},
}

var since = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

func storeFull() health.Condition {
	c := health.Condition{Code: "store_full", Level: health.LevelProblem, Since: since}
	c.Facts.SetNumber("in_use_bytes", 943718400)
	c.Facts.SetNumber("max_bytes", 1073741824)
	return c
}

func connectionFailing() health.Condition {
	c := health.Condition{Code: "connection_failing", ID: "github", Level: health.LevelWarning, Since: since}
	c.Facts.SetText("reason", "timeout")
	return c
}

func TestValidateAcceptsAWellFormedList(t *testing.T) {
	t.Parallel()
	if err := testCodes.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil", err)
	}
	if err := health.Codes(nil).Validate(); err != nil {
		t.Errorf("Codes(nil).Validate() = %v, want nil", err)
	}
}

func TestValidateNamePattern(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"a", "store_full", "http_5xx", "ipv6_unreachable"} {
		t.Run("accepts "+name, func(t *testing.T) {
			t.Parallel()
			codes := health.Codes{{
				Name: name, Level: health.LevelWarning, Meaning: "m",
				Facts: []health.FactSpec{{Name: name, Kind: health.FactText, Meaning: "m"}},
			}}
			if err := codes.Validate(); err != nil {
				t.Errorf("Validate() = %v, want nil", err)
			}
		})
	}
	for _, name := range []string{"", "5xx_http", "store__full", "store_", "_store", "Store_full", "store-full", "store full", "störe"} {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			code := health.Codes{{Name: name, Level: health.LevelWarning, Meaning: "m"}}
			if err := code.Validate(); err == nil || !strings.Contains(err.Error(), "name is not snake case") {
				t.Errorf("code name: Validate() = %v, want a snake-case refusal", err)
			}
			fact := health.Codes{{
				Name: "c", Level: health.LevelWarning, Meaning: "m",
				Facts: []health.FactSpec{{Name: name, Kind: health.FactText, Meaning: "m"}},
			}}
			if err := fact.Validate(); err == nil || !strings.Contains(err.Error(), `facts[0] "`+name+`": name is not snake case`) {
				t.Errorf("fact name: Validate() = %v, want a snake-case refusal", err)
			}
		})
	}
}

func TestValidateRefusals(t *testing.T) {
	t.Parallel()
	code := func(mut func(*health.Code)) health.Codes {
		c := health.Code{
			Name: "c", Level: health.LevelWarning, Meaning: "m",
			Facts: []health.FactSpec{{Name: "f_count", Kind: health.FactNumber, Meaning: "m"}},
		}
		mut(&c)
		return health.Codes{{Name: "first", Level: health.LevelProblem, Meaning: "m"}, c}
	}
	cases := []struct {
		name  string
		codes health.Codes
		want  string
	}{
		{"duplicate code", code(func(c *health.Code) { c.Name = "first" }), `codes[1] "first": name repeats an earlier code, codes[0], with different fields`},
		{"level outside the two", code(func(c *health.Code) { c.Level = "urgent" }), `codes[1] "c": level is neither problem nor warning`},
		{"level empty", code(func(c *health.Code) { c.Level = "" }), "level is neither problem nor warning"},
		{"code meaning empty", code(func(c *health.Code) { c.Meaning = "" }), `codes[1] "c": meaning is empty`},
		{"duplicate fact", code(func(c *health.Code) { c.Facts = append(c.Facts, c.Facts[0]) }), `facts[1] "f_count": name repeats an earlier fact`},
		{"unknown kind", code(func(c *health.Code) { c.Facts[0].Kind = "duration" }), `facts[0] "f_count": kind is not number, text or instant`},
		{"empty kind", code(func(c *health.Code) { c.Facts[0].Kind = "" }), "kind is not number, text or instant"},
		{"number without a unit", code(func(c *health.Code) { c.Facts[0].Name = "in_use" }), "unit suffix does not match kind number"},
		{"number with the instant unit", code(func(c *health.Code) { c.Facts[0].Name = "failed_at" }), "unit suffix does not match kind number"},
		{"bare unit word", code(func(c *health.Code) { c.Facts[0].Name = "bytes" }), "unit suffix does not match kind number"},
		{"instant without _at", code(func(c *health.Code) {
			c.Facts[0] = health.FactSpec{Name: "failed", Kind: health.FactInstant, Meaning: "m"}
		}), "unit suffix does not match kind instant"},
		{"instant with a number unit", code(func(c *health.Code) {
			c.Facts[0] = health.FactSpec{Name: "age_ms", Kind: health.FactInstant, Meaning: "m"}
		}), "unit suffix does not match kind instant"},
		{"text with a number unit", code(func(c *health.Code) {
			c.Facts[0] = health.FactSpec{Name: "size_bytes", Kind: health.FactText, Meaning: "m"}
		}), "unit suffix does not match kind text"},
		{"text with the instant unit", code(func(c *health.Code) {
			c.Facts[0] = health.FactSpec{Name: "started_at", Kind: health.FactText, Meaning: "m"}
		}), "unit suffix does not match kind text"},
		{"values on a number", code(func(c *health.Code) { c.Facts[0].Values = []string{"1"} }), `facts[0] "f_count": values set on a fact that is not text`},
		{"fact meaning empty", code(func(c *health.Code) { c.Facts[0].Meaning = "" }), `facts[0] "f_count": meaning is empty`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.codes.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want an error containing %q", err, tc.want)
			}
			if lines := strings.Count(err.Error(), "\n") + 1; lines != 1 {
				t.Errorf("Validate() reported %d problems, want 1: %v", lines, err)
			}
		})
	}
}

func TestValidateJoinsEveryProblem(t *testing.T) {
	t.Parallel()
	codes := health.Codes{
		{Name: "Bad", Level: health.LevelWarning},
		{Name: "ok", Level: health.LevelWarning, Meaning: "m", Facts: []health.FactSpec{{Name: "n", Kind: health.FactNumber}}},
	}
	err := codes.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want four problems")
	}
	for _, want := range []string{
		`codes[0] "Bad": name is not snake case`,
		`codes[0] "Bad": meaning is empty`,
		`codes[1] "ok": facts[0] "n": name's unit suffix does not match kind number`,
		`codes[1] "ok": facts[0] "n": meaning is empty`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Validate() = %v, missing %q", err, want)
		}
	}
}

func TestNamesKeepsListOrder(t *testing.T) {
	t.Parallel()
	got := testCodes.Names()
	want := []string{"store_full", "connection_failing", "export_failed"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("Names() = %v, want %v", got, want)
	}
	repeated := append(slices.Clone(testCodes), testCodes[0])
	if got := repeated.Names(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("Names() with a repeat = %v, want %v", got, want)
	}
	if got := health.Codes(nil).Names(); got == nil || len(got) != 0 {
		t.Errorf("Codes(nil).Names() = %#v, want an empty slice", got)
	}
}

func TestCheckAccepts(t *testing.T) {
	t.Parallel()
	withSeen := connectionFailing()
	withSeen.Seen = since.Add(-time.Hour)
	withSeen.Facts.SetInstant("last_ok_at", since.Add(-2*time.Hour))
	cases := map[string]health.Condition{
		"number facts":                    storeFull(),
		"a subject, optional fact absent": connectionFailing(),
		"seen and an instant":             withSeen,
		"no facts":                        {Code: "export_failed", Level: health.LevelWarning, Since: since},
		"empty facts map":                 {Code: "export_failed", Level: health.LevelWarning, Since: since, Facts: health.Facts{}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := testCodes.Check(c); err != nil {
				t.Errorf("Check() = %v, want nil", err)
			}
		})
	}
}

func TestCheckRefusals(t *testing.T) {
	t.Parallel()
	paris := time.FixedZone("CET", 3600)
	cases := []struct {
		name string
		c    health.Condition
		want string
	}{
		{"unknown code", health.Condition{Code: "store_ful", Level: health.LevelProblem, Since: since}, `condition "store_ful": code is not in the list`},
		{"id on a code with no subject", func() health.Condition { c := storeFull(); c.ID = "store"; return c }(), "id must be set exactly when the code has a subject"},
		{"no id on a code with a subject", func() health.Condition { c := connectionFailing(); c.ID = ""; return c }(), "id must be set exactly when the code has a subject"},
		{"level other than the code's", func() health.Condition { c := storeFull(); c.Level = health.LevelWarning; return c }(), "level is not the code's level problem"},
		{"level outside the two", func() health.Condition { c := storeFull(); c.Level = "urgent"; return c }(), "level is not the code's level problem"},
		{"zero since", func() health.Condition { c := storeFull(); c.Since = time.Time{}; return c }(), "since is zero"},
		{"since not UTC", func() health.Condition { c := storeFull(); c.Since = since.In(paris); return c }(), "since is not UTC with whole seconds"},
		{"since with a fraction", func() health.Condition { c := storeFull(); c.Since = since.Add(time.Millisecond); return c }(), "since is not UTC with whole seconds"},
		{"seen on a code that keeps none", func() health.Condition { c := storeFull(); c.Seen = since; return c }(), "seen is set on a code that keeps none"},
		{"seen with a fraction", func() health.Condition { c := connectionFailing(); c.Seen = since.Add(time.Nanosecond); return c }(), "seen is not UTC with whole seconds"},
		{"seen not UTC", func() health.Condition { c := connectionFailing(); c.Seen = since.In(paris); return c }(), "seen is not UTC with whole seconds"},
		{"required fact missing", func() health.Condition { c := storeFull(); delete(c.Facts, "max_bytes"); return c }(), `fact "max_bytes" is missing`},
		{"number as a string", func() health.Condition { c := storeFull(); c.Facts.SetText("max_bytes", "1"); return c }(), `fact "max_bytes" is not a valid number`},
		{"number as null", func() health.Condition { c := storeFull(); c.Facts["max_bytes"] = json.RawMessage("null"); return c }(), `fact "max_bytes" is not a valid number`},
		{"text as a number", func() health.Condition { c := connectionFailing(); c.Facts.SetNumber("reason", 1); return c }(), `fact "reason" is not a valid text`},
		{"text outside its values", func() health.Condition { c := connectionFailing(); c.Facts.SetText("reason", "reset"); return c }(), `fact "reason" is not a valid text`},
		{"optional instant of the wrong kind", func() health.Condition {
			c := connectionFailing()
			c.Facts.SetText("last_ok_at", "yesterday")
			return c
		}(), `fact "last_ok_at" is not a valid instant`},
		{"instant with an offset", func() health.Condition {
			c := connectionFailing()
			c.Facts.SetText("last_ok_at", "2026-12-10T10:00:00+01:00")
			return c
		}(), `fact "last_ok_at" is not a valid instant`},
		{"undeclared fact", func() health.Condition { c := storeFull(); c.Facts.SetNumber("free_bytes", 1); return c }(), `fact "free_bytes" is not declared`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := testCodes.Check(tc.c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Check() = %v, want an error containing %q", err, tc.want)
			}
			if lines := strings.Count(err.Error(), "\n") + 1; lines != 1 {
				t.Errorf("Check() reported %d problems, want 1: %v", lines, err)
			}
		})
	}
}

func TestCheckNeverQuotesAFactValue(t *testing.T) {
	t.Parallel()
	c := connectionFailing()
	c.Facts.SetText("reason", "the-planted-value")
	c.Facts.SetText("last_ok_at", "the-planted-instant")
	err := testCodes.Check(c)
	if err == nil {
		t.Fatal("Check() = nil, want two refusals")
	}
	for _, want := range []string{`fact "reason" is not a valid text`, `fact "last_ok_at" is not a valid instant`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Check() = %v, want it to report %s", err, want)
		}
	}
	if strings.Contains(err.Error(), "planted") {
		t.Errorf("Check() = %v, which quotes a fact value", err)
	}
}

func TestFactsSetNumberRefusesWhatJSONCannotCarry(t *testing.T) {
	t.Parallel()
	for name, v := range map[string]float64{"NaN": math.NaN(), "+Inf": math.Inf(1), "-Inf": math.Inf(-1)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := storeFull()
			c.Facts.SetNumber("max_bytes", v)
			if got, ok := c.Facts.Number("max_bytes"); ok {
				t.Errorf("Number() = %v, true after SetNumber(%v), want the fact gone", got, v)
			}
			if _, ok := c.Facts["max_bytes"]; ok {
				t.Error("the earlier value survived the refused one")
			}
			if err := testCodes.Check(c); err == nil || !strings.Contains(err.Error(), `fact "max_bytes" is missing`) {
				t.Errorf("Check() = %v, want the fact reported missing", err)
			}
		})
	}
	t.Run("on a nil map", func(t *testing.T) {
		t.Parallel()
		var c health.Condition
		c.Facts.SetNumber("x_count", math.NaN())
		if c.Facts != nil {
			t.Errorf("Facts = %v, want nil", c.Facts)
		}
	})
}

func TestFactsSettersOnAZeroCondition(t *testing.T) {
	t.Parallel()
	var c health.Condition
	c.Facts.SetNumber("in_use_bytes", 943718400)
	c.Facts.SetText("reason", `say "hi" <b>`)
	c.Facts.SetInstant("failed_at", time.Date(2026, 12, 10, 10, 30, 15, 999_999_999, time.FixedZone("CET", 3600)))

	if got, ok := c.Facts.Number("in_use_bytes"); !ok || got != 943718400 {
		t.Errorf("Number() = %v, %v, want 943718400, true", got, ok)
	}
	if got, ok := c.Facts.Text("reason"); !ok || got != `say "hi" <b>` {
		t.Errorf("Text() = %q, %v, want the text set", got, ok)
	}
	want := time.Date(2026, 12, 10, 9, 30, 15, 0, time.UTC)
	if got, ok := c.Facts.Instant("failed_at"); !ok || !got.Equal(want) || got.Location() != time.UTC {
		t.Errorf("Instant() = %v, %v, want %v, true", got, ok, want)
	}
	for name, want := range map[string]string{
		"in_use_bytes": `943718400`,
		"failed_at":    `"2026-12-10T09:30:15Z"`,
	} {
		if got := string(c.Facts[name]); got != want {
			t.Errorf("raw %s = %s, want %s", name, got, want)
		}
	}
}

func TestFactsGettersAnswerFalse(t *testing.T) {
	t.Parallel()
	var nilFacts health.Facts
	if _, ok := nilFacts.Number("x_count"); ok {
		t.Error("Number on a nil map answered true")
	}
	if _, ok := nilFacts.Text("x"); ok {
		t.Error("Text on a nil map answered true")
	}
	if _, ok := nilFacts.Instant("x_at"); ok {
		t.Error("Instant on a nil map answered true")
	}
	f := health.Facts{
		"num":    json.RawMessage(`12`),
		"str":    json.RawMessage(`"12"`),
		"null":   json.RawMessage(`null`),
		"obj":    json.RawMessage(`{"a":1}`),
		"huge":   json.RawMessage(`1e400`),
		"offset": json.RawMessage(`"2026-12-10T10:00:00+01:00"`),
		"bad":    json.RawMessage(`-x`),
	}
	for _, name := range []string{"str", "null", "obj", "huge", "bad", "absent"} {
		if v, ok := f.Number(name); ok {
			t.Errorf("Number(%q) = %v, true, want false", name, v)
		}
	}
	for _, name := range []string{"num", "null", "obj", "absent"} {
		if v, ok := f.Text(name); ok {
			t.Errorf("Text(%q) = %q, true, want false", name, v)
		}
	}
	for _, name := range []string{"num", "str", "null", "offset", "absent"} {
		if v, ok := f.Instant(name); ok {
			t.Errorf("Instant(%q) = %v, true, want false", name, v)
		}
	}
}

// goldenFixture is the shared wire fixture: its codes, then one condition per
// fact kind, one with seen, one with no facts, one with an optional fact
// absent, one with no id and one whose code the list does not hold.
func goldenFixture() fixture {
	codes := health.Codes{
		testCodes[0],
		testCodes[1],
		testCodes[2],
		{
			Name: "export_late", Level: health.LevelWarning,
			Facts: []health.FactSpec{
				{Name: "last_export_at", Kind: health.FactInstant, Meaning: "The newest export that passed."},
			},
			Meaning: "No export passed within its window.",
		},
	}
	full := storeFull()
	failing := connectionFailing()
	seen := connectionFailing()
	seen.ID = "gitlab"
	seen.Seen = since.Add(-10 * time.Minute)
	seen.Facts.SetText("reason", "refused")
	seen.Facts.SetInstant("last_ok_at", since.Add(-time.Hour))
	late := health.Condition{Code: "export_late", Level: health.LevelWarning, Since: since}
	late.Facts.SetInstant("last_export_at", since.Add(-48*time.Hour))
	unknown := health.Condition{Code: "disk_slow", ID: "data", Level: health.LevelProblem, Since: since}
	unknown.Facts.SetNumber("latency_ms", 412.5)
	unknown.Facts.SetText("device", "sda")
	return fixture{
		Codes: codes,
		Conditions: []health.Condition{
			full,
			failing,
			seen,
			late,
			{Code: "export_failed", Level: health.LevelWarning, Since: since},
			unknown,
		},
	}
}

type fixture struct {
	Codes      health.Codes       `json:"codes"`
	Conditions []health.Condition `json:"conditions"`
}

func encodeFixture(t *testing.T, f fixture) []byte {
	t.Helper()
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent: %v", err)
	}
	return append(b, '\n')
}

func TestConditionsGolden(t *testing.T) {
	path := filepath.Join("testdata", "conditions.golden.json")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, encodeFixture(t, goldenFixture()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v; regenerate with UPDATE_GOLDEN=1 go test . -run TestConditionsGolden in health", path, err)
	}
	t.Run("matches the encoder", func(t *testing.T) {
		if got := encodeFixture(t, goldenFixture()); !bytes.Equal(got, golden) {
			t.Errorf("the encoded fixture differs from %s; regenerate with UPDATE_GOLDEN=1 go test . -run TestConditionsGolden in health and review the diff:\n%s", path, got)
		}
	})

	var decoded fixture
	if err := json.Unmarshal(golden, &decoded); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	t.Run("round trips", func(t *testing.T) {
		if got := encodeFixture(t, decoded); !bytes.Equal(got, golden) {
			t.Errorf("re-encoding the decoded fixture changed its bytes:\n%s", got)
		}
	})
	t.Run("codes validate", func(t *testing.T) {
		if err := decoded.Codes.Validate(); err != nil {
			t.Errorf("Validate() = %v", err)
		}
	})
	t.Run("known conditions check", func(t *testing.T) {
		for i, c := range decoded.Conditions[:len(decoded.Conditions)-1] {
			if err := decoded.Codes.Check(c); err != nil {
				t.Errorf("conditions[%d]: Check() = %v", i, err)
			}
		}
	})
	t.Run("an unknown code stays readable", func(t *testing.T) {
		c := decoded.Conditions[len(decoded.Conditions)-1]
		if err := decoded.Codes.Check(c); err == nil || !strings.Contains(err.Error(), "code is not in the list") {
			t.Errorf("Check() = %v, want the code refused", err)
		}
		if v, ok := c.Facts.Number("latency_ms"); !ok || v != 412.5 {
			t.Errorf("Number(latency_ms) = %v, %v, want 412.5, true", v, ok)
		}
		if v, ok := c.Facts.Text("device"); !ok || v != "sda" {
			t.Errorf("Text(device) = %q, %v, want sda, true", v, ok)
		}
	})
	t.Run("wire shape", func(t *testing.T) {
		var raw struct {
			Conditions []map[string]json.RawMessage `json:"conditions"`
		}
		if err := json.Unmarshal(golden, &raw); err != nil {
			t.Fatal(err)
		}
		noFacts := raw.Conditions[4]
		if _, ok := noFacts["facts"]; ok {
			t.Error("a condition with no facts carries a facts key")
		}
		if _, ok := noFacts["seen"]; ok {
			t.Error("a condition with no seen carries a seen key")
		}
		if got := string(noFacts["id"]); got != `""` {
			t.Errorf("id of a code with no subject = %s, want \"\"", got)
		}
		if got := string(raw.Conditions[0]["since"]); got != `"2026-12-10T09:00:00Z"` {
			t.Errorf("since = %s, want \"2026-12-10T09:00:00Z\"", got)
		}
		if got := string(raw.Conditions[2]["seen"]); got != `"2026-12-10T08:50:00Z"` {
			t.Errorf("seen = %s, want \"2026-12-10T08:50:00Z\"", got)
		}
		var specs struct {
			Codes []struct {
				Facts []map[string]json.RawMessage `json:"facts"`
			} `json:"codes"`
		}
		if err := json.Unmarshal(golden, &specs); err != nil {
			t.Fatal(err)
		}
		if got := string(specs.Codes[0].Facts[0]["reading"]); got != "true" {
			t.Errorf("reading of in_use_bytes = %q, want true", got)
		}
		if _, ok := specs.Codes[0].Facts[1]["reading"]; ok {
			t.Error("a fact that is not a reading carries a reading key")
		}
	})
}

// TestEnumValuesListEveryConstant reads the Level and FactKind constants from
// conditions.go's source, so a constant declared later and left out of Values
// fails here.
func TestEnumValuesListEveryConstant(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "conditions.go", nil, 0)
	if err != nil {
		t.Fatalf("parse conditions.go: %v", err)
	}
	declared := map[string][]string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			id, ok := vs.Type.(*ast.Ident)
			if !ok {
				continue
			}
			for _, v := range vs.Values {
				lit, ok := v.(*ast.BasicLit)
				if !ok {
					t.Fatalf("a %s constant's value is not a literal: %T", id.Name, v)
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("unquote %s: %v", lit.Value, err)
				}
				declared[id.Name] = append(declared[id.Name], s)
			}
		}
	}
	for name, got := range map[string][]string{"Level": health.Level("").Values(), "FactKind": health.FactKind("").Values()} {
		if want := declared[name]; len(want) == 0 || !slices.Equal(got, want) {
			t.Errorf("%s.Values() = %v, want the declared constants %v", name, got, want)
		}
	}
	levels := health.Level("").Values()
	levels[0] = "changed"
	if health.Level("").Values()[0] != string(health.LevelProblem) {
		t.Error("Level.Values() shares its slice between calls")
	}
}
