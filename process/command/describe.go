package command

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// call is one operation of the description.
type call struct {
	Name, Permission, About string
	method, path            string
	bodies                  []string // the types of body it takes
	codes, common           map[string]string
	params                  []param
	operation               map[string]any
	schemas                 map[string]any
}

type param struct {
	Name     string `json:"name"`
	In       string `json:"in"`
	Required bool   `json:"required"`
}

func read(description []byte) ([]call, error) {
	var d struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
		Codes []struct {
			Code  string `json:"code"`
			About string `json:"about"`
		} `json:"x-codes"`
		Common []string `json:"x-common-codes"`
	}
	if err := json.Unmarshal(description, &d); err != nil {
		return nil, err
	}
	about, common := map[string]string{}, map[string]string{}
	for _, c := range d.Codes {
		about[c.Code] = c.About
	}
	for _, name := range d.Common {
		common[name] = about[name]
	}
	var calls []call
	for path, methods := range d.Paths {
		for method, raw := range methods {
			c := call{method: strings.ToUpper(method), path: path, schemas: d.Components.Schemas, codes: map[string]string{}, common: common}
			if err := c.read(raw, about); err != nil {
				return nil, fmt.Errorf("%s %s: %w", c.method, path, err)
			}
			calls = append(calls, c)
		}
	}
	slices.SortFunc(calls, func(a, b call) int { return strings.Compare(a.Name, b.Name) })
	return calls, nil
}

// read takes in what the description says about the call itself.
func (c *call) read(raw json.RawMessage, about map[string]string) error {
	var op struct {
		Name        string   `json:"operationId"`
		About       string   `json:"description"`
		Permission  string   `json:"x-permission"`
		Codes       []string `json:"x-codes"`
		Params      []param  `json:"parameters"`
		RequestBody struct {
			Content map[string]any `json:"content"`
		} `json:"requestBody"`
	}
	if err := json.Unmarshal(raw, &op); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &c.operation); err != nil {
		return err
	}
	if op.Name == "" {
		return errors.New("it has no name")
	}
	c.Name, c.About, c.Permission, c.params = op.Name, op.About, op.Permission, op.Params
	for _, code := range op.Codes {
		if _, ok := c.common[code]; !ok {
			c.codes[code] = about[code]
		}
	}
	c.bodies = slices.Sorted(maps.Keys(op.RequestBody.Content))
	return nil
}

// bodyHas reports whether the JSON body has a field of that name.
func (c call) bodyHas(name string) bool {
	schema := dig(c.operation, "requestBody", "content", "application/json", "schema")
	if ref, ok := schema["$ref"].(string); ok {
		schema = dig(c.schemas, strings.TrimPrefix(ref, "#/components/schemas/"))
	}
	_, ok := dig(schema, "properties")[name]
	return ok
}

func dig(v map[string]any, names ...string) map[string]any {
	for _, n := range names {
		v, _ = v[n].(map[string]any)
	}
	return v
}

// explain is what one call takes and answers, with every named schema it
// reaches, so that nobody needs the whole description to use it.
func (c call) explain() map[string]any {
	out := map[string]any{"name": c.Name, "about": c.About, "permission": c.Permission, "refusals": c.codes}
	if len(c.common) > 0 {
		out["refusals_of_every_call"] = c.common
	}
	for from, to := range map[string]string{"parameters": "fields", "requestBody": "body", "responses": "answers"} {
		if v, ok := c.operation[from]; ok {
			out[to] = v
		}
	}
	named := map[string]any{}
	c.collect(out, named)
	if len(named) > 0 {
		out["schemas"] = named
	}
	return out
}

func (c call) collect(v any, named map[string]any) {
	switch v := v.(type) {
	case map[string]any:
		if ref, ok := v["$ref"].(string); ok {
			name, ok := strings.CutPrefix(ref, "#/components/schemas/")
			if _, seen := named[name]; ok && !seen {
				named[name] = c.schemas[name]
				c.collect(c.schemas[name], named)
			}
		}
		for _, one := range v {
			c.collect(one, named)
		}
	case []any:
		for _, one := range v {
			c.collect(one, named)
		}
	}
}
