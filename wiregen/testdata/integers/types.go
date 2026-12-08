// Package integers provides fixtures for the integer kinds' decoder and
// schema bounds.
package integers

// Small is an integer type declaring a narrower range than its kind.
type Small int

// Range bounds a Small.
func (Small) Range() (lo, hi int64) { return -3, 3 }

// Safe is an int64 within JavaScript's safe integers.
type Safe int64

// Range bounds a Safe to ±(2^53 - 1).
func (Safe) Range() (lo, hi int64) { return -(1<<53 - 1), 1<<53 - 1 }

// USafe is a uint64 declaring a Range, which httpwire takes only on a
// signed integer type.
type USafe uint64

// Range bounds a USafe to 0 to 2^53 - 1.
func (USafe) Range() (lo, hi int64) { return 0, 1<<53 - 1 }

// UNegative is a uint64 declaring a Range below its kind's.
type UNegative uint64

// Range bounds a UNegative to -5 to -1.
func (UNegative) Range() (lo, hi int64) { return -5, -1 }

// Wide declares a range wider than JavaScript's safe integers.
type Wide int64

// Range bounds a Wide.
func (Wide) Range() (lo, hi int64) { return 0, 1<<63 - 1 }

// Counts holds one field of each integer shape.
type Counts struct {
	Values map[string]uint8 `json:"values"`
	Inner  Inner            `json:"inner"`
	List   []Safe           `json:"list"`
	I64    Safe             `json:"i64"`
	U32    uint32           `json:"u32"`
	F      float64          `json:"f"`
	I      int32            `json:"i"`
	I8     int8             `json:"i8"`
	U8     uint8            `json:"u8"`
	Small  Small            `json:"small"`
}

// Inner nests an integer.
type Inner struct {
	N int32 `json:"n"`
}

// Unreachable declares a range no JavaScript number holds exactly, within
// its kind's.
type Unreachable int64

// Range bounds an Unreachable.
func (Unreachable) Range() (lo, hi int64) { return 1 << 60, 1 << 61 }

// Narrow declares a range past its kind's.
type Narrow int8

// Range bounds a Narrow.
func (Narrow) Range() (lo, hi int64) { return 300, 400 }

// Outside holds the integer types whose Range wiregen refuses.
type Outside struct {
	U  Unreachable `json:"u"`
	N  Narrow      `json:"n"`
	US USafe       `json:"us"`
	UN UNegative   `json:"un"`
}

// Machine holds the integer kinds whose width is the target's.
type Machine struct {
	I int     `json:"i"`
	U uint    `json:"u"`
	P uintptr `json:"p"`
}

// MachineQuery is a query string whose key's width is the target's.
type MachineQuery struct {
	Key int `json:"key"`
}

// Floats holds float collection elements.
type Floats struct {
	List   []float64          `json:"list"`
	Values map[string]float64 `json:"values"`
}
