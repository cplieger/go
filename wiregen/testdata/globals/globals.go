// Package globals holds wire types named as globals the generated client
// uses.
package globals

// AbortSignal is an item.
type AbortSignal struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Promise is a job start's request.
type Promise struct {
	Item string `json:"item"`
}

// Map is a job start's answer.
type Map struct {
	ID string `json:"id"`
}

// TypeError is an event's data.
type TypeError struct {
	At int32 `json:"at"`
}
