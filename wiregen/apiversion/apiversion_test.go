package apiversion_test

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3/apiversion"
)

// released is the document of the last stable release, in the form wiregen
// writes: a list, a write under a key, and a stream.
const released = `{
  "openapi": "3.1.0",
  "info": {"title": "Fixture", "version": "3.4", "description": "Words."},
  "tags": [{"name": "jobs", "description": "Words."}],
  "x-topics": [{"name": "jobs", "adapter": "jobhttp"}],
  "x-error-codes": {
    "job_refused": {"status": 409, "no_effect": true, "remediation": "Words."},
    "not_found": {"status": 404, "no_effect": true, "remediation": "Words."}
  },
  "paths": {
    "/api/jobs/{id}": {
      "get": {
        "operationId": "jobs.get", "summary": "Words", "description": "Words.", "tags": ["jobs"],
        "x-adapter": "jobhttp", "x-access": {"class": "scoped", "scope": "read"}, "security": [{"session": ["read"]}, {"key": ["read"]}],
        "x-changes": ["jobs"],
        "x-searches": ["name", "id"],
        "parameters": [
          {"name": "id", "in": "path", "required": true, "schema": {"type": "string", "maxLength": 8, "x-max-bytes": 8}},
          {"name": "state", "in": "query", "required": false, "schema": {"type": "string", "enum": ["done", "failed"]}}
        ],
        "responses": {
          "200": {"description": "OK", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Job"}}}},
          "404": {"description": "Not Found", "x-error-codes": ["not_found"],
            "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Envelope", "properties": {"code": {"enum": ["not_found"]}, "detail": {"not": {}}}}}}}
        }
      }
    },
    "/api/jobs": {
      "post": {
        "operationId": "jobs.start", "summary": "Words", "tags": ["jobs"],
        "x-access": {"class": "session"}, "security": [{"session": []}], "x-idempotency": {"window_s": 600}, "x-resend": {"by": "key"}, "x-check": {"operation": "jobs.start.check", "warns": ["slow"]}, "x-max-body-bytes": 65536,
        "x-reasons": {"job_refused": {"listed": ["busy"]}},
        "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Start"}}}},
        "responses": {
          "202": {"description": "Accepted", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Job"}}}},
          "409": {"description": "Conflict", "x-error-codes": ["job_refused"],
            "content": {"application/json": {"schema": {"oneOf": [{"$ref": "#/components/schemas/Envelope.job_refused"}], "discriminator": {"propertyName": "code", "mapping": {"job_refused": "#/components/schemas/Envelope.job_refused"}}}}}}
        }
      }
    },
    "/api/live": {
      "get": {
        "operationId": "live.stream", "summary": "Words", "tags": ["live"], "x-access": {"class": "public"}, "security": [],
        "responses": {"200": {"description": "OK", "content": {"text/event-stream": {"schema": {"type": "string"}, "x-events": {"job": {"$ref": "#/components/schemas/Job"}}}}}}
      }
    }
  },
  "components": {
    "securitySchemes": {"session": {"type": "apiKey", "in": "cookie", "name": "s"}, "key": {"type": "http", "scheme": "bearer"}},
    "schemas": {
      "Job": {"type": "object", "additionalProperties": true, "required": ["id", "state", "why", "step", "shape"], "properties": {
        "offers": {"$ref": "#/components/schemas/Offers"},
        "id": {"type": "string", "maxLength": 8, "description": "Words."},
        "state": {"type": "string", "enum": ["done", "failed"]},
        "why": {"type": "string", "maxLength": 20, "x-extensible-enum": ["stopped"]},
        "step": {"type": "integer", "minimum": 0, "maximum": 9},
        "note": {"type": ["string", "null"]},
        "parent": {"anyOf": [{"$ref": "#/components/schemas/Job"}, {"type": "null"}]},
        "tags": {"type": "array", "items": {"type": "string"}, "maxItems": 5},
        "shape": {"$ref": "#/components/schemas/Shape"}
      }},
      "Offers": {"type": "array", "items": {"oneOf": [{"$ref": "#/components/schemas/Offers.stop"}], "discriminator": {"propertyName": "call", "mapping": {"stop": "#/components/schemas/Offers.stop"}}, "x-extensible-one-of": true}},
      "Offers.stop": {"type": "object", "required": ["call"], "x-offer-holds": ["modes"], "properties": {"call": {"const": "stop"}, "modes": {"type": "array", "items": {"type": "string"}}, "blocked": {"type": "string", "x-extensible-enum": ["job_done"]}}},
      "Offers.wait": {"type": "object", "required": ["call"], "properties": {"call": {"const": "wait"}}},
      "Shape": {"oneOf": [{"$ref": "#/components/schemas/Shape.dot"}], "discriminator": {"propertyName": "kind", "mapping": {"dot": "#/components/schemas/Shape.dot"}}},
      "Shape.dot": {"type": "object", "required": ["kind"], "properties": {"kind": {"const": "dot"}}},
      "Shape.box": {"type": "object", "required": ["kind"], "properties": {"kind": {"const": "box"}}},
      "Start": {"type": "object", "additionalProperties": false, "required": ["name"], "properties": {
        "name": {"type": "string", "maxLength": 20},
        "mode": {"type": "string", "enum": ["fast", "slow"]},
        "each": {"type": "object", "additionalProperties": {"type": "integer"}, "propertyNames": {"maxLength": 9}}
      }},
      "Envelope": {"type": "object", "properties": {"code": {"type": "string"}, "detail": {}}},
      "Envelope.job_refused": {"type": "object", "required": ["code"], "properties": {"code": {"const": "job_refused", "type": "string"}, "detail": {"$ref": "#/components/schemas/Refused"}}},
      "Refused": {"type": "object", "required": ["job"], "properties": {"job": {"type": "string"}}}
    }
  }
}`

type object = map[string]any

func document(t *testing.T) object {
	t.Helper()
	var d object
	if err := json.Unmarshal([]byte(released), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// at walks d by the keys of path, an index into a list among them.
func at(t *testing.T, d any, path ...any) object {
	t.Helper()
	for _, p := range path {
		switch p := p.(type) {
		case string:
			m, _ := d.(object)
			d = m[p]
		case int:
			l, _ := d.([]any)
			if p >= len(l) {
				t.Fatalf("no item %d in %v", p, path)
			}
			d = l[p]
		}
	}
	m, ok := d.(object)
	if !ok {
		t.Fatalf("nothing at %v", path)
	}
	return m
}

func text(t *testing.T, d object, version string) []byte {
	t.Helper()
	at(t, d, "info")["version"] = version
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type change struct {
	edit func(t *testing.T, d object)
	want string // the change's line; "" for none
}

// Each case changes one thing of the released document. swap reads the pair
// the other way round.
type versionCase struct {
	change
	number string // the version the change needs
	swap   bool
}

func get(t *testing.T, d object) object {
	return at(t, d, "paths", "/api/jobs/{id}", "get")
}

func post(t *testing.T, d object) object { return at(t, d, "paths", "/api/jobs", "post") }

func stream(t *testing.T, d object) object { return at(t, d, "paths", "/api/live", "get") }

func schema(t *testing.T, d object, name string) object {
	return at(t, d, "components", "schemas", name)
}

func field(t *testing.T, d object, name, prop string) object {
	return at(t, schema(t, d, name), "properties", prop)
}

// sessionsOnly makes the job's call one for sessions, as wiregen writes it.
func sessionsOnly(t *testing.T, d object) {
	get(t, d)["security"], get(t, d)["x-access"] = []any{object{"session": []any{}}}, object{"class": "session"}
}

// forKinds is a header the guard reads from some kinds of caller.
func forKinds(kinds object) object {
	return object{"name": "App-Reason", "in": "header", "required": false, "schema": object{"type": "string"}, "x-principal-kinds": kinds}
}

const (
	inGet    = "GET /api/jobs/{id} (jobs.get, from jobhttp): "
	inPost   = "POST /api/jobs (jobs.start): "
	inStream = "GET /api/live (live.stream): "
)

func TestCheckSaysWhichNumberAChangeNeeds(t *testing.T) {
	const none, second, first = "3.4", "3.5", "4.0"
	for name, c := range map[string]versionCase{
		"nothing": {change{func(*testing.T, object) {}, ""}, none, false},
		"words": {change{func(t *testing.T, d object) {
			at(t, d, "info")["description"], d["tags"] = "Other.", []any{}
			get(t, d)["summary"], get(t, d)["description"] = "Other", "Other."
			field(t, d, "Job", "id")["description"] = "Other."
			at(t, d, "x-error-codes", "not_found")["remediation"] = "Other."
		}, ""}, none, false},

		"a call is gone": {change{func(t *testing.T, d object) { delete(at(t, d, "paths"), "/api/live") }, inStream + "the call is gone"}, first, false},
		"a call is new":  {change{func(t *testing.T, d object) { delete(at(t, d, "paths"), "/api/live") }, inStream + "the call is new"}, second, true},
		"a new call shadows another": {change{func(t *testing.T, d object) {
			at(t, d, "paths")["/api/jobs/stats"] = object{"get": get(t, document(t))}
		}, "GET /api/jobs/stats (jobs.get, from jobhttp): the new call takes a path that another one answered before"}, first, false},
		"a call has another name":       {change{func(t *testing.T, d object) { get(t, d)["operationId"] = "jobs.read" }, "GET /api/jobs/{id} (jobs.read, from jobhttp): the call was named jobs.get"}, first, false},
		"a call asks for another right": {change{func(t *testing.T, d object) { at(t, get(t, d), "x-access")["scope"] = "admin" }, inGet + `the call no longer takes the scope "read"`}, first, false},
		"a call takes another right too": {change{func(t *testing.T, d object) {
			at(t, get(t, d), "x-access")["or"] = []any{"admin"}
		}, inGet + `the call takes the scope "admin"`}, second, false},
		"a call takes one of its rights no more": {change{func(t *testing.T, d object) {
			at(t, get(t, d), "x-access")["or"] = []any{"admin"}
		}, inGet + `the call no longer takes the scope "admin"`}, first, true},
		"a call names its right second": {change{func(t *testing.T, d object) {
			at(t, get(t, d), "x-access")["scope"], at(t, get(t, d), "x-access")["or"] = "admin", []any{"read"}
		}, inGet + `the call takes the scope "admin"`}, second, false},
		"a code leaves the answers for the findings": {change{func(t *testing.T, d object) {
			delete(at(t, post(t, d), "responses"), "409")
			at(t, post(t, d), "responses")["400"] = object{"description": "Bad Request", "x-finding-codes": []any{"job_refused"}}
			delete(post(t, d), "x-reasons")
			d["x-findings"] = object{"job_refused": object{"remediation": "Other."}}
		}, inPost + "the call can also find job_refused"}, second, false},
		"a refusal that was there has findings": {change{func(t *testing.T, d object) {
			at(t, post(t, d), "responses", "409")["x-finding-codes"] = []any{"slow"}
		}, inPost + "the call can also find slow"}, second, false},
		"a call finds one code no more": {change{func(t *testing.T, d object) {
			at(t, post(t, d), "responses", "202")["x-finding-codes"] = []any{"slow"}
		}, inPost + "the call no longer finds slow"}, second, true},
		"a call asks for a recent sign-in": {change{func(t *testing.T, d object) { at(t, post(t, d), "x-access")["recent_auth"] = "step_up" }, inPost + "the call asks for another recent_auth"}, first, false},
		"a call no longer asks for one":    {change{func(t *testing.T, d object) { at(t, post(t, d), "x-access")["recent_auth"] = "step_up" }, inPost + "the call no longer asks for recent_auth"}, second, true},
		"a call no longer takes a key": {change{func(t *testing.T, d object) {
			sessionsOnly(t, d)
		}, inGet + `the call no longer takes the sign-in "key"`}, first, false},
		"a call takes a key too": {change{func(t *testing.T, d object) {
			sessionsOnly(t, d)
		}, inGet + `the call also takes the sign-in "key"`}, second, true},
		"a call takes both kinds by one sign-in": {change{func(t *testing.T, d object) {
			post(t, d)["security"], post(t, d)["x-access"] = []any{object{"session": []any{"write"}}}, object{"class": "scoped", "scope": "write"}
		}, inPost + "the call also takes an API key"}, second, false},
		"a call takes sessions no more": {change{func(t *testing.T, d object) {
			at(t, get(t, d), "x-access")["class"] = "key"
		}, inGet + "the call asks for another class"}, first, false},
		"a call asked for nothing and now for a sign-in": {change{func(t *testing.T, d object) {
			post(t, d)["security"] = []any{}
		}, inPost + `the call now takes the sign-in "session", and before it asked for none`}, first, true},
		"a call may also be made without a sign-in": {change{func(t *testing.T, d object) {
			post(t, d)["security"] = []any{object{"session": []any{}}, object{}}
		}, inPost + "the call also takes no sign-in"}, second, false},
		"a new header is demanded of keys alone": {change{func(t *testing.T, d object) {
			get(t, d)["parameters"] = append(get(t, d)["parameters"].([]any), forKinds(object{"key": object{"required": true}}))
		}, inGet + "the header App-Reason is new and must be sent from a key"}, first, false},
		"a new header is taken from keys alone": {change{func(t *testing.T, d object) {
			get(t, d)["parameters"] = append(get(t, d)["parameters"].([]any), forKinds(object{"key": object{"required": false}}))
		}, inGet + "the header App-Reason is new"}, second, false},
		"a call needs a sign-in now": {change{func(t *testing.T, d object) {
			stream(t, d)["security"], stream(t, d)["x-access"] = []any{object{"session": []any{}}}, object{"class": "session"}
		}, inStream + "the call now needs a sign-in"}, first, false},
		"a call is for persons only now":       {change{func(t *testing.T, d object) { post(t, d)["x-person-only"] = object{"actions": []any{"job_start"}} }, inPost + `only a person may now do "job_start"`}, first, false},
		"a call needs a key for repeats":       {change{func(t *testing.T, d object) { delete(post(t, d), "x-idempotency") }, inPost + "the call now needs an Idempotency-Key"}, first, true},
		"a repeat is known for a shorter time": {change{func(t *testing.T, d object) { at(t, post(t, d), "x-idempotency")["window_s"] = 60 }, inPost + "a repeated write is recognised for a shorter time (60 s, before 600 s)"}, first, false},
		"a repeat is known for a longer time":  {change{func(t *testing.T, d object) { at(t, post(t, d), "x-idempotency")["window_s"] = 900 }, inPost + "a repeated write is recognised for a longer time"}, second, false},
		"a save may be sent again no more":     {change{func(t *testing.T, d object) { post(t, d)["x-resend"] = object{"by": "never"} }, inPost + "a client may no longer send the write again by its key"}, first, false},
		"a save may be sent again now":         {change{func(t *testing.T, d object) { post(t, d)["x-resend"] = object{"by": "never"} }, inPost + "a client may now send the write again by itself, by its key"}, second, true},
		"another code says that it is gone":    {change{func(t *testing.T, d object) { post(t, d)["x-resend"] = object{"by": "key", "gone": "job_gone"} }, inPost + "a repeat that finds nothing answers job_gone, before none"}, first, false},
		"a check warns of something new": {change{func(t *testing.T, d object) {
			post(t, d)["x-check"] = object{"operation": "jobs.start.check", "warns": []any{"slow", "full"}}
		}, inPost + "the call's check can also warn with full"}, second, false},
		"a check warns of less":   {change{func(t *testing.T, d object) { post(t, d)["x-check"] = object{"operation": "jobs.start.check"} }, inPost + "the call's check no longer warns with slow"}, second, false},
		"a check is another call": {change{func(t *testing.T, d object) { at(t, post(t, d), "x-check")["operation"] = "jobs.look" }, inPost + "x-check changed its operation"}, first, false},
		"a text is marked as a secret": {change{func(t *testing.T, d object) {
			field(t, d, "Start", "name")["format"], field(t, d, "Start", "name")["writeOnly"] = "password", true
		}, ""}, none, false},
		"a smaller body":                {change{func(t *testing.T, d object) { post(t, d)["x-max-body-bytes"] = 1024 }, inPost + "the limit x-max-body-bytes of the request's body is now 1024, before 65536"}, first, false},
		"a larger body":                 {change{func(t *testing.T, d object) { post(t, d)["x-max-body-bytes"] = 99999 }, inPost + "the limit x-max-body-bytes of the request's body is now 99999, before 65536"}, second, false},
		"a search looks into less":      {change{func(t *testing.T, d object) { get(t, d)["x-searches"] = []any{"name"} }, inGet + `its search no longer looks into "id"`}, first, false},
		"a search looks into more":      {change{func(t *testing.T, d object) { get(t, d)["x-searches"] = []any{"name"} }, inGet + `its search looks into "id" too`}, second, true},
		"a read names a list no longer": {change{func(t *testing.T, d object) { delete(get(t, d), "x-changes") }, inGet + `it no longer names the list "jobs", so an open page misses its changes`}, first, false},

		"a search term is gone":      {change{func(t *testing.T, d object) { get(t, d)["parameters"] = []any{at(t, get(t, d), "parameters", 0)} }, inGet + "the query state is gone"}, first, false},
		"a search term is new":       {change{func(t *testing.T, d object) { get(t, d)["parameters"] = []any{at(t, get(t, d), "parameters", 0)} }, inGet + "the query state is new"}, second, true},
		"a search term must be sent": {change{func(t *testing.T, d object) { at(t, get(t, d), "parameters", 1)["required"] = true }, inGet + "the query state must now be sent"}, first, false},
		"a search term takes a new word": {change{func(t *testing.T, d object) {
			at(t, get(t, d), "parameters", 1, "schema")["enum"] = []any{"done", "failed", "new"}
		}, inGet + "the words of the query state now hold new"}, second, false},
		"a search term takes a word less": {change{func(t *testing.T, d object) { at(t, get(t, d), "parameters", 1, "schema")["enum"] = []any{"done"} }, inGet + "the words of the query state no longer hold failed"}, first, false},

		"a request's field is gone":      {change{func(t *testing.T, d object) { delete(at(t, schema(t, d, "Start"), "properties"), "mode") }, inPost + "the request's field mode is gone"}, first, false},
		"a request's field is new":       {change{func(t *testing.T, d object) { delete(at(t, schema(t, d, "Start"), "properties"), "mode") }, inPost + "the request's field mode is new"}, second, true},
		"a request's field must be sent": {change{func(t *testing.T, d object) { schema(t, d, "Start")["required"] = []any{"name", "mode"} }, inPost + "the request's field mode must now be sent"}, first, false},
		"a new field must be sent": {change{func(t *testing.T, d object) {
			at(t, schema(t, d, "Start"), "properties")["who"] = object{"type": "string"}
			schema(t, d, "Start")["required"] = []any{"name", "who"}
		}, inPost + "the request's field who is new and must be sent"}, first, false},
		"a request's limit is stricter":  {change{func(t *testing.T, d object) { field(t, d, "Start", "name")["maxLength"] = 10 }, inPost + "the limit maxLength of the request's field name is now 10, before 20"}, first, false},
		"a request's limit is wider":     {change{func(t *testing.T, d object) { delete(field(t, d, "Start", "name"), "maxLength") }, inPost + "the limit maxLength of the request's field name is now none, before 20"}, second, false},
		"a request's lower limit is new": {change{func(t *testing.T, d object) { field(t, d, "Start", "name")["minLength"] = 2 }, inPost + "the limit minLength of the request's field name is now 2, before none"}, first, false},
		"a request's field takes null":   {change{func(t *testing.T, d object) { field(t, d, "Start", "name")["type"] = []any{"string", "null"} }, inPost + "the request's field name can now be null"}, second, false},
		"a request's map takes other values": {change{func(t *testing.T, d object) {
			at(t, field(t, d, "Start", "each"), "additionalProperties")["type"] = "string"
		}, inPost + "the request's field each{} is now string, before integer"}, first, false},
		"a request's default changes": {change{func(t *testing.T, d object) { field(t, d, "Start", "mode")["default"] = "slow" }, inPost + "the request's field mode changed its default"}, first, false},

		"an answer's field is gone":        {change{func(t *testing.T, d object) { delete(at(t, schema(t, d, "Job"), "properties"), "note") }, inPost + "the answer's field note is gone"}, first, false},
		"an answer's field is new":         {change{func(t *testing.T, d object) { delete(at(t, schema(t, d, "Job"), "properties"), "note") }, inPost + "the answer's field note is new"}, second, true},
		"an answer's field can be missing": {change{func(t *testing.T, d object) { schema(t, d, "Job")["required"] = []any{"id", "state", "why", "shape"} }, inPost + "the answer's field step can now be missing"}, first, false},
		"an answer's field can be null":    {change{func(t *testing.T, d object) { field(t, d, "Job", "id")["type"] = []any{"string", "null"} }, inPost + "the answer's field id can now be null"}, first, false},
		"an answer's object is never null": {change{func(t *testing.T, d object) {
			at(t, schema(t, d, "Job"), "properties")["parent"] = object{"$ref": "#/components/schemas/Job"}
		}, inPost + "the answer's field parent can no longer be null"}, second, false},
		"an answer's limit is wider":    {change{func(t *testing.T, d object) { field(t, d, "Job", "step")["maximum"] = 99 }, inPost + "the limit maximum of the answer's field step is now 99, before 9"}, first, false},
		"an answer's limit is stricter": {change{func(t *testing.T, d object) { field(t, d, "Job", "step")["minimum"] = 1 }, inPost + "the limit minimum of the answer's field step is now 1, before 0"}, second, false},
		"an answer has a new word":      {change{func(t *testing.T, d object) { field(t, d, "Job", "state")["enum"] = []any{"done", "failed", "held"} }, inPost + "the words of the answer's field state now hold held"}, first, false},
		"an open list has a new word": {change{func(t *testing.T, d object) {
			field(t, d, "Job", "why")["x-extensible-enum"] = []any{"stopped", "held"}
		}, inPost + "the words of the answer's field why now hold held"}, second, false},
		"a list is opened": {change{func(t *testing.T, d object) {
			f := field(t, d, "Job", "state")
			f["x-extensible-enum"] = f["enum"]
			delete(f, "enum")
		}, inPost + "the words of the answer's field state can now hold a word nobody listed"}, first, false},
		"an open list is closed": {change{func(t *testing.T, d object) {
			f := field(t, d, "Job", "state")
			f["x-extensible-enum"], f["maxLength"], f["x-max-bytes"] = f["enum"], 20, 20
			delete(f, "enum")
		}, ""}, none, true},
		"an answer has a new case": {change{func(t *testing.T, d object) {
			at(t, schema(t, d, "Shape"), "discriminator", "mapping")["box"] = "#/components/schemas/Shape.box"
		}, inPost + `the answer's field shape now has the case kind "box"`}, first, false},
		"another call is offered": {change{func(t *testing.T, d object) {
			at(t, schema(t, d, "Offers"), "items", "discriminator", "mapping")["wait"] = "#/components/schemas/Offers.wait"
		}, inPost + `the answer's field offers[] now has the case call "wait"`}, second, false},
		"a call is no longer offered": {change{func(t *testing.T, d object) {
			at(t, schema(t, d, "Offers"), "items", "discriminator", "mapping")["wait"] = "#/components/schemas/Offers.wait"
		}, inPost + `the answer's field offers[] no longer has the case call "wait"`}, second, true},
		"an offer is blocked by another code": {change{func(t *testing.T, d object) {
			field(t, d, "Offers.stop", "blocked")["x-extensible-enum"] = []any{"job_done", "job_held"}
		}, inPost + "the words of the answer's field offers[].blocked now hold job_held"}, second, false},
		"an open offer can lack what it had": {change{func(t *testing.T, d object) {
			delete(schema(t, d, "Offers.stop"), "x-offer-holds")
		}, inPost + "the answer's field offers[] can lack modes while the call is open"}, first, false},
		"an open offer always has more": {change{func(t *testing.T, d object) {
			delete(schema(t, d, "Offers.stop"), "x-offer-holds")
		}, inPost + "the answer's field offers[] always has modes while the call is open"}, second, true},
		"an offer can end now": {change{func(t *testing.T, d object) {
			at(t, schema(t, d, "Offers.stop"), "properties")["blocked_from"] = object{"type": "string", "format": "date-time"}
		}, inPost + `the answer's field offers[] "stop" can name a code while it is still open`}, first, false},
		"an offer gains its first code": {change{func(t *testing.T, d object) {
			field(t, d, "Offers.stop", "blocked")["x-extensible-enum"] = []any{}
		}, inPost + "the words of the answer's field offers[].blocked now hold job_done"}, second, true},
		"a plain answer has a member of that name": {change{func(t *testing.T, d object) {
			at(t, schema(t, d, "Refused"), "properties")["blocked_from"] = object{"type": "string"}
		}, inPost + "the refusal job_refused's field detail.blocked_from is new"}, second, false},
		"a union is opened": {change{func(t *testing.T, d object) {
			schema(t, d, "Shape")["x-extensible-one-of"] = true
		}, inPost + "the answer's field shape can now have a case nobody listed"}, first, false},
		"an answer's list holds other items": {change{func(t *testing.T, d object) { at(t, field(t, d, "Job", "tags"), "items")["type"] = "integer" }, inPost + "the answer's field tags[] is now integer, before string"}, first, false},
		"another success status": {change{func(t *testing.T, d object) {
			at(t, get(t, d), "responses")["204"] = object{"description": "No Content"}
		}, inGet + "the call now also answers 204"}, first, false},
		"another media type": {change{func(t *testing.T, d object) {
			at(t, get(t, d), "responses", "200", "content")["text/csv"] = object{}
		}, inGet + "the answer can now be text/csv"}, first, false},
		"an event is new": {change{func(t *testing.T, d object) {
			at(t, stream(t, d), "responses", "200", "content", "text/event-stream", "x-events")["tick"] = object{"type": "object"}
		}, inStream + "the event tick is new"}, second, false},
		"an event is gone": {change{func(t *testing.T, d object) {
			delete(at(t, stream(t, d), "responses", "200", "content", "text/event-stream", "x-events"), "job")
		}, inStream + "the event job is gone"}, first, false},

		"a new refusal": {change{func(t *testing.T, d object) {
			at(t, get(t, d), "responses")["410"] = object{"x-error-codes": []any{"gone"}}
		}, inGet + "the call can also be refused with gone"}, second, false},
		"a refusal in place of another": {change{func(t *testing.T, d object) {
			at(t, get(t, d), "responses", "404")["x-error-codes"] = []any{"job_unknown"}
		}, inGet + "the call answers job_unknown in place of not_found"}, first, false},
		"a refusal's status": {change{func(t *testing.T, d object) {
			r := at(t, get(t, d), "responses")
			r["410"] = r["404"]
			delete(r, "404")
		}, inGet + "the refusal not_found answers 410, before 404"}, first, false},
		"a refusal may have done something": {change{func(t *testing.T, d object) {
			at(t, d, "x-error-codes", "not_found")["no_effect"] = false
		}, inGet + "the refusal not_found changed its no_effect"}, first, false},
		"a refusal's detail loses a field": {change{func(t *testing.T, d object) {
			delete(at(t, schema(t, d, "Refused"), "properties"), "job")
			delete(schema(t, d, "Refused"), "required")
		}, inPost + "the refusal job_refused's field detail.job is gone"}, first, false},
		"a refusal with reasons is gone": {change{func(t *testing.T, d object) {
			delete(at(t, post(t, d), "responses"), "409")
			delete(post(t, d), "x-reasons")
		}, inPost + "the call is no longer refused with job_refused"}, second, false},
		"a refusal has a new reason": {change{func(t *testing.T, d object) {
			at(t, post(t, d), "x-reasons", "job_refused")["listed"] = []any{"busy", "late"}
		}, inPost + "the reasons of the refusal job_refused now hold late"}, first, false},

		"an answer loses its body": {change{func(t *testing.T, d object) { delete(at(t, get(t, d), "responses", "200"), "content") }, inGet + "the answer no longer has a body"}, first, false},
		"one of two media types goes": {change{func(t *testing.T, d object) {
			at(t, get(t, d), "responses", "200", "content")["text/csv"] = object{}
		}, inGet + "the answer is no longer text/csv"}, second, true},
		"a refusal's envelope loses a promise": {change{func(t *testing.T, d object) {
			at(t, schema(t, d, "Envelope"), "properties")["message"] = object{"type": "string"}
		}, inGet + "the refusal not_found's field message is gone"}, first, true},
		"a refusal has a detail now": {change{func(t *testing.T, d object) {
			at(t, get(t, d), "responses", "404", "content", "application/json", "schema", "properties")["detail"] = object{"type": "object"}
		}, inGet + "the refusal not_found's field detail is new"}, second, false},
		"a condition on a call with no typed sign-in": {change{func(t *testing.T, d object) {
			post(t, d)["security"], at(t, post(t, d), "x-access")["recent_auth"] = []any{}, "step_up"
		}, inPost + "the call asks for another recent_auth"}, first, false},
		"a required field nobody describes": {change{func(t *testing.T, d object) { schema(t, d, "Start")["required"] = []any{"name", "secret"} }, inPost + "the request's field secret is new and must be sent"}, first, false},
		"something unknown that is null":    {change{func(t *testing.T, d object) { get(t, d)["x-later"] = nil }, inGet + "the call changed its x-later"}, first, false},
		"something beside a named type": {change{func(t *testing.T, d object) {
			at(t, schema(t, d, "Job"), "properties")["shape"] = object{"$ref": "#/components/schemas/Shape", "minProperties": 2}
		}, inPost + "the answer's field shape changed its minProperties"}, first, false},
		"a required field whose name JSON writes otherwise": {change{func(t *testing.T, d object) {
			at(t, schema(t, d, "Start"), "properties")["r&d"] = object{"type": "string"}
			schema(t, d, "Start")["required"] = []any{"name", "r&d"}
		}, inPost + "the request's field r&d is new and must be sent"}, first, false},
		"a map takes more names":                 {change{func(t *testing.T, d object) { delete(field(t, d, "Start", "each"), "propertyNames") }, inPost + "the names in the request's field each can now be anything"}, second, false},
		"a map takes fewer names":                {change{func(t *testing.T, d object) { delete(field(t, d, "Start", "each"), "propertyNames") }, inPost + "the names in the request's field each can no longer be anything"}, first, true},
		"an open list loses its words":           {change{func(t *testing.T, d object) { delete(field(t, d, "Job", "why"), "x-extensible-enum") }, ""}, none, false},
		"a topic is gone":                        {change{func(_ *testing.T, d object) { delete(d, "x-topics") }, `the topic "jobs" is gone`}, first, false},
		"a sign-in travels elsewhere":            {change{func(t *testing.T, d object) { at(t, d, "components", "securitySchemes", "session")["name"] = "t" }, `the way to sign in "session" changed its name`}, first, false},
		"something of a call nobody knows":       {change{func(t *testing.T, d object) { get(t, d)["x-later"] = true }, inGet + "the call changed its x-later"}, first, false},
		"something of a value nobody knows":      {change{func(t *testing.T, d object) { field(t, d, "Job", "id")["pattern"] = "^a" }, inPost + "the answer's field id changed its pattern"}, first, false},
		"something of the document nobody knows": {change{func(_ *testing.T, d object) { d["x-later"] = true }, "the document changed its x-later"}, first, false},
	} {
		t.Run(name, func(t *testing.T) {
			was, now := document(t), document(t)
			c.edit(t, now)
			if c.swap {
				was, now = now, was
			}
			before := text(t, was, "3.4")
			enough := map[string]bool{none: c.number == none, second: c.number != first, first: true}
			for version, ok := range enough {
				err := apiversion.Check(before, text(t, now, version))
				if (err == nil) != ok {
					t.Errorf("version %s: Check = %v, want it taken: %v", version, err, ok)
				}
				if err != nil && !strings.Contains(err.Error(), "number: "+c.want) {
					t.Errorf("version %s: Check = %v, want the line %q", version, err, c.want)
				}
			}
		})
	}
}

func TestCheckRefusesALowerVersion(t *testing.T) {
	d := document(t)
	before := text(t, d, "3.4")
	for _, version := range []string{"3.3", "2.9"} {
		if err := apiversion.Check(before, text(t, d, version)); err == nil || !strings.Contains(err.Error(), "it must be 3.4 or higher") {
			t.Errorf("Check of %s after 3.4 = %v, want it refused", version, err)
		}
	}
}

// A type that names itself ends, and a change in one that several calls
// share is named for each of them.
func TestCheckNamesEachCallASharedTypeReaches(t *testing.T) {
	d := document(t)
	field(t, d, "Job", "id")["maxLength"] = 9
	err := apiversion.Check([]byte(released), text(t, d, "3.4"))
	if err == nil || strings.Count(err.Error(), "maxLength") != 3 {
		t.Fatalf("Check = %v, want the change named for two calls and an event", err)
	}
	for _, at := range []string{inGet, inPost, inStream} {
		if !strings.Contains(err.Error(), at) {
			t.Errorf("Check = %v, want a line for %s", err, at)
		}
	}
}

// A key's scope stands on each of its sign-ins too, and counts once.
func TestCheckCountsAScopeOnce(t *testing.T) {
	was, now := document(t), document(t)
	get(t, was)["security"], get(t, was)["x-access"] = []any{object{"key": []any{"read"}}}, object{"class": "key", "scope": "read"}
	get(t, now)["security"], get(t, now)["x-access"] = []any{object{"key": []any{}}}, object{"class": "key"}
	if err := apiversion.Check(text(t, was, "3.4"), text(t, now, "3.5")); err != nil {
		t.Errorf("Check of a key that needs no scope any more = %v, want an addition", err)
	}
	want := "first number: " + inGet + "the call asks for another scope"
	if err := apiversion.Check(text(t, now, "3.4"), text(t, was, "3.5")); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Check of a key that needs a scope = %v, want %q", err, want)
	}
}

// A header that sessions had to send stays theirs to send when keys may call
// too, whom the server does not ask for it.
func TestCheckComparesAHeaderForTheCallersOfBefore(t *testing.T) {
	was, now := document(t), document(t)
	csrf := object{"name": "Csrf", "in": "header", "required": true, "schema": object{"type": "string"}}
	post(t, was)["parameters"] = []any{csrf}
	post(t, now)["parameters"] = []any{object{
		"name": "Csrf", "in": "header", "required": false, "schema": object{"type": "string"},
		"x-principal-kinds": object{"session": object{"required": true}},
	}}
	post(t, now)["security"], post(t, now)["x-access"] = []any{object{"session": []any{"write"}}, object{"key": []any{"write"}}}, object{"class": "scoped", "scope": "write"}
	if err := apiversion.Check(text(t, was, "3.4"), text(t, now, "3.5")); err != nil {
		t.Errorf("Check = %v, want an addition", err)
	}
	at(t, post(t, now), "parameters", 0)["x-principal-kinds"] = object{"key": object{"required": true}}
	want := "first number: " + inPost + "the header Csrf is no longer read from a session"
	if err := apiversion.Check(text(t, was, "3.4"), text(t, now, "3.5")); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Check = %v, want %q", err, want)
	}
}

// A field that moved one step into a type that holds itself ends, and holds
// the same JSON.
func TestCheckEndsWhereOneSideNamesWhatTheOtherWrites(t *testing.T) {
	was, now := document(t), document(t)
	for _, d := range []object{was, now} {
		at(t, d, "components", "schemas")["Tree"] = object{"type": "object", "additionalProperties": object{"type": "object", "additionalProperties": object{"$ref": "#/components/schemas/Tree"}}}
	}
	at(t, schema(t, was, "Job"), "properties")["tree"] = object{"$ref": "#/components/schemas/Tree"}
	at(t, schema(t, now, "Job"), "properties")["tree"] = object{"type": "object", "additionalProperties": object{"$ref": "#/components/schemas/Tree"}}
	if err := apiversion.Check(text(t, was, "3.4"), text(t, now, "3.4")); err != nil {
		t.Errorf("Check = %v, want no change", err)
	}
}

// A nullable type written in place holds itself too.
func TestCheckEndsOnANullableTypeThatHoldsItself(t *testing.T) {
	d := document(t)
	at(t, d, "components", "schemas")["Job"] = object{"anyOf": []any{
		object{"type": "object", "properties": object{"next": object{"$ref": "#/components/schemas/Job"}}},
		object{"type": "null"},
	}}
	b := text(t, d, "3.4")
	if err := apiversion.Check(b, b); err != nil {
		t.Errorf("Check of a document with itself = %v", err)
	}
}

// Two limits that one float64 holds alike are two limits.
func TestCheckComparesLimitsExactly(t *testing.T) {
	d := document(t)
	field(t, d, "Start", "name")["maxLength"] = json.Number("9007199254740993")
	before := text(t, d, "3.4")
	field(t, d, "Start", "name")["maxLength"] = json.Number("9007199254740992")
	want := "the request's field name is now 9007199254740992, before 9007199254740993"
	if err := apiversion.Check(before, text(t, d, "3.5")); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Check = %v, want a line holding %q", err, want)
	}
}

func TestCheckBoundsItsLines(t *testing.T) {
	d := document(t)
	props := at(t, schema(t, d, "Job"), "properties")
	for i := range 300 {
		props["f"+strconv.Itoa(i)] = object{"type": "string"}
	}
	err := apiversion.Check(text(t, d, "3.4"), []byte(released))
	if err == nil || strings.Count(err.Error(), "\n") > 102 || !strings.Contains(err.Error(), "more") {
		t.Errorf("Check names %d lines, want at most 100 and how many more", strings.Count(err.Error(), "\n"))
	}
}

// A release with no error code is compared like any other.
func TestCheckComparesAReleaseWithoutErrors(t *testing.T) {
	empty := []byte(`{"openapi": "3.1.0", "info": {"title": "Fixture", "version": "3.4"}, "paths": {}}`)
	if err := apiversion.Check(empty, text(t, document(t), "3.4")); err == nil || !strings.Contains(err.Error(), "must be 3.5 or higher") {
		t.Errorf("Check = %v, want the version 3.5 for the calls that were added", err)
	}
	if err := apiversion.Check(empty, text(t, document(t), "3.5")); err != nil {
		t.Errorf("Check of 3.5 = %v", err)
	}
}

func TestCheckTellsWhatItCannotRead(t *testing.T) {
	good := text(t, document(t), "3.4")
	for name, c := range map[string]struct {
		released, now []byte
		want          error
	}{
		"no JSON released": {[]byte("nonsense"), good, apiversion.ErrInput},
		"no JSON now":      {good, []byte("nonsense"), apiversion.ErrInput},
		"no version now":   {good, []byte("{}"), apiversion.ErrInput},
		"a release that explains errors at each call": {[]byte(strings.Replace(released, `"x-error-codes": ["not_found"]`, `"x-error-codes": {"not_found": {"status": 404, "no_effect": true, "remediation": "Words."}}`, 1)), good, apiversion.ErrNoVersion},
		"a release before versions":                   {text(t, document(t), "1.0.0"), good, apiversion.ErrNoVersion},
	} {
		if err := apiversion.Check(c.released, c.now); !errors.Is(err, c.want) {
			t.Errorf("%s: Check = %v, want %v", name, err, c.want)
		}
	}
}
