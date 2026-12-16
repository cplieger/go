package health

func comparableType[T comparable]() {}

// These exported structs stay comparable across compatible releases:
// gorelease reports the loss as an incompatible change.
var _ = []func(){
	comparableType[Check],
	comparableType[Lease],
	comparableType[Loop],
	comparableType[LoopSpec],
	comparableType[Series],
	comparableType[Status],
}
