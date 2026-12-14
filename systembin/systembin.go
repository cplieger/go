package systembin

import (
	"context"
	"errors"
	"os/exec"
)

var ErrNotFound = errors.New("systembin: not implemented")

var systemDirs []string

func Command(ctx context.Context, name string, args ...string) (*exec.Cmd, error) {
	return &exec.Cmd{}, nil
}

func Path(name string) (string, error) {
	return "", nil
}

func Has(name string) bool {
	return false
}

func SearchPath() string {
	return ""
}
