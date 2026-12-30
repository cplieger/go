package filesafe

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// ttyFormEnv makes the test binary the child of [TestOpens_TakeNoTerminal].
const ttyFormEnv = "FILESAFE_TTY_FORM"

// ttyForms are the opens of a name that can hold a terminal. "a plain open" is the
// control: it takes the terminal, so the others are judged where one can be taken.
var ttyForms = map[string]func(path string) (*os.File, error){
	"a plain open": func(path string) (*os.File, error) { return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) },
	"openRead":     openRead,
	"openNoFollow": openNoFollow,
	"openLeafAt": func(path string) (*os.File, error) {
		dir, err := os.Open(filepath.Dir(path))
		if err != nil {
			return nil, err
		}
		return openLeafAt(dir, filepath.Base(path), path, os.O_RDONLY)
	},
	"OpenRegularInRoot": func(path string) (*os.File, error) {
		root, err := os.OpenRoot(filepath.Dir(path))
		if err != nil {
			return nil, err
		}
		if _, _, err = OpenRegularInRoot(root, filepath.Base(path)); !errors.Is(err, ErrNotRegular) {
			return nil, fmt.Errorf("OpenRegularInRoot = %w, want ErrNotRegular", err)
		}
		return nil, nil
	},
}

// A session leader without a terminal, as a service is, that opens one by a name
// somebody else chose does not get it as its own.
func TestOpens_TakeNoTerminal(t *testing.T) {
	if form := os.Getenv(ttyFormEnv); form != "" {
		// The end of a terminal ends the process that has it, here before it could say so.
		signal.Ignore(syscall.SIGHUP)
		if _, err := ttyForms[form](newTerminal(t)); err != nil {
			t.Fatal(err)
		}
		// /dev/tty is the controlling terminal, and ENXIO without one.
		_, err := os.OpenFile("/dev/tty", os.O_RDONLY|syscall.O_NOCTTY, 0)
		fmt.Printf("terminal taken: %v, none: %v\n", err == nil, errors.Is(err, syscall.ENXIO))
		return
	}
	if _, err := os.Stat("/dev/ptmx"); err != nil {
		t.Skipf("no pseudo terminals here: %v", err)
	}
	for form := range ttyForms {
		t.Run(form, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestOpens_TakeNoTerminal$", "-test.count=1")
			cmd.Env = append(os.Environ(), ttyFormEnv+"="+form)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("the child: %v\n%s", err, out)
			}
			taken := form == "a plain open"
			if want := fmt.Sprintf("terminal taken: %v, none: %v\n", taken, !taken); !strings.Contains(string(out), want) {
				t.Errorf("the child says %q, want %q", out, want)
			}
		})
	}
}

// newTerminal makes a pseudo terminal that lives as long as the test and returns its
// path (pts(4)).
func newTerminal(t *testing.T) string {
	t.Helper()
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ptmx.Close() })
	var unlock, number int32
	err = withFD(ptmx, func(fd int) error {
		for request, arg := range map[uintptr]*int32{syscall.TIOCSPTLCK: &unlock, syscall.TIOCGPTN: &number} {
			if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), request, uintptr(unsafe.Pointer(arg))); errno != 0 {
				return errno
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("/dev/pts/%d", number)
}
