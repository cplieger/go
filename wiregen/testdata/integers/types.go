// Package integers provides fixtures for the integer kinds' decoder and
// schema bounds.
package integers

// Small is an integer type declaring a narrower range than its kind.
type Small int

// Range bounds a Small.
func (Small) Range() (lo, hi int64) { return -3, 3 }

// Wide declares a range wider than JavaScript's safe integers.
type Wide int64

// Range bounds a Wide.
func (Wide) Range() (lo, hi int64) { return 0, 1<<63 - 1 }

// Counts holds one field of each integer shape.
type Counts struct {
	Values map[string]uint8 `json:"values"`
	Inner  Inner            `json:"inner"`
	List   []int64          `json:"list"`
	I      int              `json:"i"`
	I64    int64            `json:"i64"`
	U64    uint64           `json:"u64"`
	Wide   Wide             `json:"wide"`
	F      float64          `json:"f"`
	I8     int8             `json:"i8"`
	U8     uint8            `json:"u8"`
	Small  Small            `json:"small"`
}

// Inner nests an integer.
type Inner struct {
	N int32 `json:"n"`
}

// Unreachable declares a range no JavaScript number holds exactly.
type Unreachable int64

// Range bounds an Unreachable.
func (Unreachable) Range() (lo, hi int64) { return 1 << 60, 1 << 61 }

// Narrow declares a range past its kind's.
type Narrow uint8

// Range bounds a Narrow.
func (Narrow) Range() (lo, hi int64) { return 300, 400 }

// Outside holds the integer types whose Range nothing can satisfy.
type Outside struct {
	U Unreachable `json:"u"`
	N Narrow      `json:"n"`
}

// Machine holds the integer kinds whose width is the target's.
type Machine struct {
	I int     `json:"i"`
	U uint    `json:"u"`
	P uintptr `json:"p"`
}

// Floats holds float collection elements.
type Floats struct {
	List   []float64          `json:"list"`
	Values map[string]float64 `json:"values"`
}
