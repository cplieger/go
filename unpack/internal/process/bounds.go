package process

import (
	"syscall"
	"unsafe"
)

// Bounds is what a program may take before the system ends it or gives it no more. 0 is no bound.
type Bounds struct {
	Seconds uint64 // of the processor; then it gets SIGXCPU, and a second later it is killed
	Memory  uint64 // the bytes it may write to: its heap, its private maps and the stacks of its threads but the first
}

// set bounds the program pid. It never raises a bound that stands, which takes a right the app may not have.
func (b Bounds) set(pid int) error {
	for resource, most := range map[int]syscall.Rlimit{
		syscall.RLIMIT_CPU: {Cur: b.Seconds, Max: b.Seconds + 1}, syscall.RLIMIT_DATA: {Cur: b.Memory, Max: b.Memory},
	} {
		if most.Cur == 0 {
			continue
		}
		var l syscall.Rlimit
		err := prlimit(pid, resource, nil, &l)
		if err == nil {
			l.Cur, l.Max = min(l.Cur, most.Cur), min(l.Max, most.Max)
			err = prlimit(pid, resource, &l, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// prlimit is prlimit(2), which package syscall has for the calling process alone.
func prlimit(pid, resource int, to, from *syscall.Rlimit) error {
	_, _, errno := syscall.RawSyscall6(syscall.SYS_PRLIMIT64, uintptr(pid), uintptr(resource), //nolint:gosec // both are positive
		uintptr(unsafe.Pointer(to)), uintptr(unsafe.Pointer(from)), 0, 0) //nolint:gosec // the call takes both by address
	if errno != 0 {
		return errno
	}
	return nil
}
