// Package sends holds a table that takes each kind of value the binder
// reads at each place a request carries one, with every limit it can have.
package sends

import (
	"net/http"
	"reflect"

	"github.com/cplieger/go/httpwire"
)

// Name is a text of 2 to 5 bytes.
type Name string

// Bytes bounds a name.
func (Name) Bytes() (lo, hi int) { return 2, 5 }

// Level is a number with limits of its own.
type Level int32

// Range bounds a level.
func (Level) Range() (lo, hi int64) { return -3, 7 }

// Color is one of two words.
type Color string

// Values are the colors.
func (Color) Values() []string { return []string{"red", "blue"} }

// Bytes bounds a color.
func (Color) Bytes() (lo, hi int) { return 1, 8 }

// Shape is one of two words, to which an answer may add.
type Shape string

// Values are the shapes.
func (Shape) Values() []string { return []string{"round", "flat"} }

// Bytes bounds a shape.
func (Shape) Bytes() (lo, hi int) { return 1, 8 }

// Open lets an answer carry another shape.
func (Shape) Open() bool { return true }

// Names is a list of one or two names.
type Names []Name

// Count bounds the names.
func (Names) Count() (lo, hi int) { return 1, 2 }

// Levels is a list of two or three levels.
type Levels []Level

// Count bounds the levels.
func (Levels) Count() (lo, hi int) { return 2, 3 }

// Colors is a list of one or two colors.
type Colors []Color

// Count bounds the colors.
func (Colors) Count() (lo, hi int) { return 1, 2 }

// Flags is a list of one or two flags.
type Flags []bool

// Count bounds the flags.
func (Flags) Count() (lo, hi int) { return 1, 2 }

// Path has a value of each kind in the path.
type Path struct {
	Name  Name  `json:"name"`
	Level Level `json:"level"`
	Color Color `json:"color"`
	Flag  bool  `json:"flag"`
}

// Query has a value and a list of each kind.
type Query struct {
	Whole  int    `json:"whole"`
	Word   Name   `json:"word,omitempty"`
	Tiny   int8   `json:"tiny,omitempty"`
	Count  uint   `json:"count,omitempty"`
	On     bool   `json:"on,omitempty"`
	Tint   Color  `json:"tint,omitempty"`
	Form   Shape  `json:"form,omitempty"`
	Text   Level  `json:"text,omitempty,string"`
	Truth  bool   `json:"truth,omitempty,string"`
	Names  Names  `json:"names,omitempty"`
	Levels Levels `json:"levels,omitempty"`
	Colors Colors `json:"colors,omitempty"`
	Flags  Flags  `json:"flags,omitempty"`
}

// Headers has a value of each kind.
type Headers struct {
	Name  Name  `header:"Sends-Name,omitempty"`
	Level Level `header:"Sends-Level,omitempty"`
	Color Color `header:"Sends-Color,omitempty"`
	Flag  bool  `header:"Sends-Flag,omitempty"`
}

// Body has a number in each form a JSON body gives one.
type Body struct {
	Whole  int            `json:"whole"`
	Level  Level          `json:"level"`
	Tiny   uint8          `json:"tiny"`
	Maybe  *int64         `json:"maybe,omitempty"`
	List   []int16        `json:"list"`
	Map    map[string]int `json:"map"`
	Inner  Inner          `json:"inner"`
	Choice Choice         `json:"choice"`
}

// Inner holds a number one member down.
type Inner struct {
	N uint32 `json:"n"`
}

// Choice is a union whose one case holds a number.
type Choice struct {
	Kind string `json:"kind"`
	N    Level  `json:"n,omitempty"`
}

type choiceSome struct {
	N Level `json:"n,omitempty"`
}

// Cases names Choice's cases.
func (Choice) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"some": reflect.TypeFor[choiceSome]()}
}

// Table answers a fresh, underived table of a read and a write.
func Table() *httpwire.Table {
	c, err := httpwire.NewCatalog()
	if err != nil {
		panic(err)
	}
	public := httpwire.Access{Class: httpwire.Public}
	return &httpwire.Table{
		Catalog: c,
		Prefix:  "/api",
		Areas:   []httpwire.Area{{Name: "sends", Description: "What a client sends."}},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "sends.get", Method: http.MethodGet, Path: "/sends/{name}/{level}/{color}/{flag}", Access: public,
				Summary: "Read", Description: "Answers nothing.",
				Params: reflect.TypeFor[Path](), Query: reflect.TypeFor[Query](), Headers: reflect.TypeFor[Headers](),
			},
			{
				Name: "sends.put", Method: http.MethodPost, Path: "/sends/put", Access: public,
				Summary: "Write", Description: "Answers nothing.", Request: reflect.TypeFor[Body](),
			},
		},
	}
}
