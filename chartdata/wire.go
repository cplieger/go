package chartdata

import (
	"reflect"
	"strings"

	"github.com/cplieger/go/measure/v3"
)

// WireTypes returns every struct type this package puts on the wire, the
// twelve frames, their parts, FrameEvent, Read and Count, for an app's code
// generator to register beside WireEnums, such as with wiregen.TypeOf. A
// frame's name ends in Frame and a part's starts with Frame, so an app's own
// types rarely meet them, but an app type named Read or Count needs another
// name: wiregen refuses a clash by name. Each call returns a fresh slice.
func WireTypes() []reflect.Type {
	return []reflect.Type{
		reflect.TypeFor[SeriesFrame](),
		reflect.TypeFor[BinsFrame](),
		reflect.TypeFor[CategoriesFrame](),
		reflect.TypeFor[BoxesFrame](),
		reflect.TypeFor[PointsFrame](),
		reflect.TypeFor[GridFrame](),
		reflect.TypeFor[CalendarFrame](),
		reflect.TypeFor[TreeFrame](),
		reflect.TypeFor[FlowFrame](),
		reflect.TypeFor[EventsFrame](),
		reflect.TypeFor[StatesFrame](),
		reflect.TypeFor[ValueFrame](),
		reflect.TypeFor[FrameEvent](),
		reflect.TypeFor[FrameRef](),
		reflect.TypeFor[FrameNote](),
		reflect.TypeFor[FrameSeries](),
		reflect.TypeFor[FrameBoxes](),
		reflect.TypeFor[FrameUnits](),
		reflect.TypeFor[FramePoints](),
		reflect.TypeFor[FrameGridAxis](),
		reflect.TypeFor[FrameTreePart](),
		reflect.TypeFor[FrameTreeGroup](),
		reflect.TypeFor[FrameFlowNode](),
		reflect.TypeFor[FrameFlowLink](),
		reflect.TypeFor[FrameTimes](),
		reflect.TypeFor[FrameMeter](),
		reflect.TypeFor[Read](),
		reflect.TypeFor[Count](),
	}
}

// WireEnums returns the string enums on the wire, FrameType, FrameAxis,
// FrameEventKind and measure.ReadState, for an app's code generator to
// register beside WireTypes, such as with wiregen.EnumRef{Type:
// wiregen.TypeOf(t)}, so the frame's type, an axis, an event's kind and a
// read's state are typed by their members. ReadState's bare name is taken
// too, so an app type or enum named ReadState needs another name: wiregen
// refuses a clash by name. Each call returns a fresh slice.
func WireEnums() []reflect.Type {
	return []reflect.Type{
		reflect.TypeFor[FrameType](),
		reflect.TypeFor[FrameAxis](),
		reflect.TypeFor[FrameEventKind](),
		reflect.TypeFor[measure.ReadState](),
	}
}

// WireUnion is a wire struct tagged by one of its fields: each of Cases'
// keys is a value of the field Tag names, listing the wire names of the
// other fields that value allows.
type WireUnion struct {
	Type  reflect.Type
	Cases map[string][]string
	Tag   string
}

// WireUnions returns the tagged wire structs, FrameEvent by its kind, for an
// app's code generator to register beside WireTypes, such as with
// wiregen.Union, so each kind of event is typed by its own fields. Each
// case lists the wire names of the members FrameEvent.Cases gives that
// kind, in field order. Each call returns fresh values.
func WireUnions() []WireUnion {
	tag, cases := FrameEvent{}.Cases()
	lists := make(map[string][]string, len(cases))
	for kind, ct := range cases {
		for f := range ct.Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			lists[kind] = append(lists[kind], name)
		}
	}
	return []WireUnion{{Type: reflect.TypeFor[FrameEvent](), Tag: tag, Cases: lists}}
}
