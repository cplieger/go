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
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		t.Skip(err)
	}
	defer f.Close()
	var passed []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 {
			continue
		}
		mount := fields[4]
		parent := filepath.Dir(mount)
		if strings.Contains(mount, `\`) || parent != "/dev" || !otherDevice(parent, mount) {
			continue
		}
		err := checkClearable(parent)
		if err != nil && strings.Contains(err.Error(), "mount point") {
			return
		}
		if err == nil {
			passed = append(passed, mount)
		}
	}
	if len(passed) == 0 {
		t.Skip("no mount point of another device under /dev")
	}
	t.Errorf("checkClearable(/dev) passed, though /dev holds the mount points %q", passed)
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
