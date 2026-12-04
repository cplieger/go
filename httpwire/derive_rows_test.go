package httpwire_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

// Derive refuses two rows of one method whose patterns can match one
// request, in either order and across a mount, since a call built for one
// would reach the other's handler; rows of two methods pass.
func TestDeriveRefusesOverlappingRoutes(t *testing.T) {
	byID := httpwire.Endpoint{Name: "jobs.stop", Method: http.MethodPost, Path: "/jobs/{id}", Params: reflect.TypeFor[jobParams]()}
	current := httpwire.Endpoint{Name: "jobs.current", Method: http.MethodPost, Path: "/jobs/current"}
	for name, rows := range map[string][]httpwire.Endpoint{
		"a wildcard then a literal": {byID, current},
		"a literal then a wildcard": {current, byID},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			for _, ep := range rows {
				addRow(ep)(tb)
			}
			_, err := httpwire.Derive(tb, guardCodes)
			if err == nil || !strings.Contains(err.Error(), `"jobs.stop"`) || !strings.Contains(err.Error(), `"jobs.current"`) || !strings.Contains(err.Error(), "overlap") {
				t.Errorf("Derive = %v, want the two rows refused as overlapping", err)
			}
		})
	}
	t.Run("a table row and a mount row", func(t *testing.T) {
		tb := fixtureTable(t)
		addRow(httpwire.Endpoint{Name: "auth.key", Method: http.MethodGet, Path: "/auth/{id}", Params: reflect.TypeFor[jobParams](), Response: reflect.TypeFor[job]()})(tb)
		if _, err := httpwire.Derive(tb, guardCodes); err == nil || !strings.Contains(err.Error(), `"auth.keys"`) {
			t.Errorf("Derive = %v, want auth.key refused beside the mount's auth.keys", err)
		}
	})
	t.Run("two methods", func(t *testing.T) {
		tb := fixtureTable(t)
		addRow(current)(tb)
		if _, err := httpwire.Derive(tb, guardCodes); err != nil {
			t.Errorf("Derive = %v, want POST /jobs/current beside GET /jobs/{id} accepted", err)
		}
	})
}

// checkedByPointer embeds a pointer to Checked, which the bound walk
// would not reach.
type checkedByPointer struct {
	*httpwire.Checked[checkedItem]
}

// Derive refuses an answer reaching Checked or List through a pointer,
// since the bounds those answers are held to read the value itself.
func TestDeriveRefusesAPointerAnswer(t *testing.T) {
	for name, typ := range map[string]reflect.Type{
		"a pointer to Checked":      reflect.TypeFor[*httpwire.Checked[checkedItem]](),
		"an embedded pointer":       reflect.TypeFor[checkedByPointer](),
		"a pointer to a List":       reflect.TypeFor[*httpwire.List[job]](),
		"a pointer to a plain type": nil,
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			if typ != nil {
				row(tb, "jobs.get").Response = typ
			} else {
				row(tb, "jobs.get").Response = reflect.TypeFor[*job]()
			}
			_, err := httpwire.Derive(tb, guardCodes)
			if refused := err != nil && strings.Contains(err.Error(), "pointer"); refused != (typ != nil) {
				t.Errorf("Derive = %v, want a pointer refusal %v", err, typ != nil)
			}
		})
	}
}

// New refuses a document whose success answers differ from the row's: a
// status the row does not answer, a status it answers missing, a body on a
// 204 and none where the row answers one.
func TestNewRefusesADocumentDisagreeingOnSuccesses(t *testing.T) {
	op := func(paths map[string]any, path, method string) map[string]any {
		return paths[path].(map[string]any)[method].(map[string]any)["responses"].(map[string]any)
	}
	for name, tc := range map[string]struct {
		edit func(paths map[string]any)
		want string
	}{
		"another status": {func(p map[string]any) {
			r := op(p, "/api/jobs/{id}", "get")
			r["201"] = r["200"]
			delete(r, "200")
		}, `row "jobs.get"`},
		"a status missing": {func(p map[string]any) { delete(op(p, "/api/events/wait", "get"), "204") }, `row "events.wait"`},
		"a body on a 204": {func(p map[string]any) {
			op(p, "/api/settings", "patch")["204"] = map[string]any{"description": "No Content", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{}}}}
		}, `row "settings.save"`},
		"no body where the row answers one": {func(p map[string]any) {
			op(p, "/api/jobs/{id}", "get")["200"] = map[string]any{"description": "OK"}
		}, `row "jobs.get"`},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			c.opts["schema"] = httpwire.WithSchema(editDoc(t, tc.edit))
			if _, err := c.build(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("New = %v, want a refusal naming %s", err, tc.want)
			}
		})
	}
}

// A Keyed row's operation requires the headers the binder requires of it:
// Idempotency-Key and Wire-Version.
func TestNewRefusesAKeyedOperationMissingItsHeaders(t *testing.T) {
	for _, header := range []string{"Idempotency-Key", "Wire-Version"} {
		t.Run(header, func(t *testing.T) {
			c := newCase(t)
			c.opts["schema"] = httpwire.WithSchema(editDoc(t, func(p map[string]any) {
				o := p["/api/jobs"].(map[string]any)["post"].(map[string]any)
				kept := []any{}
				for _, v := range o["parameters"].([]any) {
					if m := v.(map[string]any); !strings.EqualFold(m["name"].(string), header) {
						kept = append(kept, v)
					}
				}
				o["parameters"] = kept
			}))
			if _, err := c.build(); err == nil || !strings.Contains(err.Error(), header) {
				t.Errorf("New = %v, want a refusal naming %s", err, header)
			}
		})
	}
}

// A DocumentBinding serves the document at 200 with no-store, so New
// refuses it on a row declaring another status or Cacheable.
func TestDocumentBindingRefusesAnotherStatus(t *testing.T) {
	for name, edit := range map[string]func(*httpwire.Endpoint){
		"a 201":     func(ep *httpwire.Endpoint) { ep.Status = http.StatusCreated },
		"Cacheable": func(ep *httpwire.Endpoint) { ep.Cacheable = true },
	} {
		t.Run(name, func(t *testing.T) {
			tb := documentTable("")
			for i := range tb.Endpoints {
				if tb.Endpoints[i].Name == "meta.document" {
					edit(&tb.Endpoints[i])
				}
			}
			if _, err := httpwire.New(tb, documentBindings(), httpwire.WithSchema(documentDoc(""))); err == nil || !strings.Contains(err.Error(), "DocumentBinding") {
				t.Errorf("New = %v, want the DocumentBinding refused", err)
			}
		})
	}
}

// ParseSchema refuses a union whose case reaches a $ref cycle, and returns
// instead of resolving the union's members first.
func TestParseSchemaRefusesACycleUnderAUnion(t *testing.T) {
	doc := schemaDoc(`{"Root":{"oneOf":[{"$ref":"#/components/schemas/Loop"}],"discriminator":{"propertyName":"kind","mapping":{"a":"#/components/schemas/Loop"}}},
"Loop":{"$ref":"#/components/schemas/Loop"}}`)
	done := make(chan error, 1)
	go func() { _, err := httpwire.ParseSchema([]byte(doc)); done <- err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "cycle") {
			t.Errorf("ParseSchema = %v, want the cycle refused", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ParseSchema did not return")
	}
}

// ParseSchema refuses a document missing a member OpenAPI 3.1.0 requires
// of the objects it reads (sections 4.8.1, 4.8.2, 4.8.12, 4.8.13, 4.8.17).
func TestParseSchemaRefusesAMissingRequiredMember(t *testing.T) {
	base := func() map[string]any {
		var m map[string]any
		if err := json.Unmarshal([]byte(opDoc(`{"operationId":"op","parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}}],
"requestBody":{"required":true,"content":{"application/json":{"schema":{}}}},
"responses":{"200":{"description":"OK"}}}`)), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	get := func(m map[string]any) map[string]any {
		return m["paths"].(map[string]any)["/v1/x"].(map[string]any)["get"].(map[string]any)
	}
	if _, err := httpwire.ParseSchema(mustJSON(t, base())); err != nil {
		t.Fatalf("ParseSchema of the complete document: %v", err)
	}
	for name, edit := range map[string]func(map[string]any){
		"no info":         func(m map[string]any) { delete(m, "info") },
		"no info title":   func(m map[string]any) { delete(m["info"].(map[string]any), "title") },
		"no info version": func(m map[string]any) { delete(m["info"].(map[string]any), "version") },
		"no response description": func(m map[string]any) {
			delete(get(m)["responses"].(map[string]any)["200"].(map[string]any), "description")
		},
		"no request body content":       func(m map[string]any) { delete(get(m)["requestBody"].(map[string]any), "content") },
		"a path parameter not required": func(m map[string]any) { delete(get(m)["parameters"].([]any)[0].(map[string]any), "required") },
	} {
		t.Run(name, func(t *testing.T) {
			m := base()
			edit(m)
			if _, err := httpwire.ParseSchema(mustJSON(t, m)); err == nil {
				t.Error("ParseSchema accepted the document")
			}
		})
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type tinyCount int8

func (tinyCount) Range() (lo, hi int64) { return 0, 200 }

type tinyHeaders struct {
	Count tinyCount `header:"X-Count"`
}

// Derive refuses a Range its Go type cannot hold, which would publish
// values the binder refuses.
func TestDeriveRefusesARangePastItsType(t *testing.T) {
	if err := httpwire.CheckHeaders(reflect.TypeFor[tinyHeaders](), ""); err == nil || !strings.Contains(err.Error(), "Range") {
		t.Errorf("CheckHeaders = %v, want the Range past int8 refused", err)
	}
}
