package chartdata

import "reflect"

// Values lists the frame types in declaration order, the members a wire
// document and a request binder list for a FrameType. Each call returns a
// fresh slice.
func (FrameType) Values() []string {
	return []string{
		string(TypeSeries), string(TypeBins), string(TypeCategories), string(TypeBoxes),
		string(TypePoints), string(TypeGrid), string(TypeCalendar), string(TypeTree),
		string(TypeFlow), string(TypeEvents), string(TypeStates), string(TypeValue),
	}
}

// Values lists the axes in declaration order. Each call returns a fresh
// slice.
func (FrameAxis) Values() []string { return []string{string(AxisTime), string(AxisValue)} }

// Values lists the event kinds in declaration order. Each call returns a
// fresh slice.
func (FrameEventKind) Values() []string {
	return []string{string(KindAppend), string(KindReplace), string(KindReset), string(KindSet)}
}

// The members each kind of FrameEvent sends besides its kind, as the
// FrameEvent fields of the same names.
type (
	appendEvent struct {
		X      *float64   `json:"x,omitempty"`
		X1     *float64   `json:"x1,omitempty"`
		X2     *float64   `json:"x2,omitempty"`
		Key    string     `json:"key"`
		Values []*float64 `json:"values,omitempty"`
	}
	replaceEvent struct {
		X1     *float64   `json:"x1,omitempty"`
		X2     *float64   `json:"x2,omitempty"`
		Open   *bool      `json:"open,omitempty"`
		Key    string     `json:"key"`
		Values []*float64 `json:"values,omitempty"`
	}
	resetEvent struct {
		At  *UnixMilli `json:"at,omitempty"`
		Key string     `json:"key"`
	}
	setEvent struct {
		Series     *SeriesFrame     `json:"series,omitempty"`
		Bins       *BinsFrame       `json:"bins,omitempty"`
		Categories *CategoriesFrame `json:"categories,omitempty"`
		Boxes      *BoxesFrame      `json:"boxes,omitempty"`
		Points     *PointsFrame     `json:"points,omitempty"`
		Grid       *GridFrame       `json:"grid,omitempty"`
		Calendar   *CalendarFrame   `json:"calendar,omitempty"`
		Tree       *TreeFrame       `json:"tree,omitempty"`
		Flow       *FlowFrame       `json:"flow,omitempty"`
		Events     *EventsFrame     `json:"events,omitempty"`
		States     *StatesFrame     `json:"states,omitempty"`
		Value      *ValueFrame      `json:"value,omitempty"`
		Key        string           `json:"key"`
	}
)

// Cases names FrameEvent's tag, kind, and per kind the struct whose members
// that kind sends besides it, as a request binder and a code generator read
// a tagged union. Each call returns a fresh map.
func (FrameEvent) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{
		string(KindAppend):  reflect.TypeFor[appendEvent](),
		string(KindReplace): reflect.TypeFor[replaceEvent](),
		string(KindReset):   reflect.TypeFor[resetEvent](),
		string(KindSet):     reflect.TypeFor[setEvent](),
	}
}
