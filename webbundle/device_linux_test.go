package webbundle

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// checkClearable refuses a directory holding a mount point of another
// device. A mount point under /dev, such as /dev/shm, stands in for one
// under Out; checkClearable only reads.
func TestCheckClearableRefusesAMountPoint(t *testing.T) {
	t.Parallel()
	mount := devMount(t)
	if err := checkClearable("/dev"); err == nil || !strings.Contains(err.Error(), "mount point") {
		t.Fatalf("checkClearable(/dev) = %v, though /dev holds the mount point %s", err, mount)
	}
}

// devMount returns a mount point of another device directly under /dev,
// skipping the test when /dev holds none.
func devMount(t *testing.T) string {
	t.Helper()
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		t.Skip(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 {
			continue
		}
		mount := fields[4]
		if !strings.Contains(mount, `\`) && filepath.Dir(mount) == "/dev" && otherDevice("/dev", mount) {
			return mount
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	t.Skip("no mount point of another device under /dev")
	return ""
}

func otherDevice(a, b string) bool {
	ia, erra := os.Stat(a)
	ib, errb := os.Stat(b)
	if erra != nil || errb != nil || !ib.IsDir() {
		return false
	}
	sa, oka := ia.Sys().(*syscall.Stat_t)
	sb, okb := ib.Sys().(*syscall.Stat_t)
	return oka && okb && sa.Dev != sb.Dev
}
