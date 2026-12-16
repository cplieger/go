package health

// comparableType compiles only for a comparable T.
func comparableType[T comparable]() {}

// A release that ships a type comparable promises it stays so, and gorelease
// reports the loss as an incompatible change. Each exported struct that is
// comparable today is listed, so a field that breaks that fails the build.
var _ = []func(){
	comparableType[Check],
	comparableType[Lease],
	comparableType[Loop],
	comparableType[LoopSpec],
	comparableType[Series],
	comparableType[Status],
}
