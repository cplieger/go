package systembin_test

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/cplieger/go/core/systembin"
)

func ExamplePath() {
	_, err := systembin.Path("/bin/sh")
	fmt.Println(errors.Is(err, systembin.ErrNotFound))
	// Output: true
}

func ExampleCommand() {
	cmd, err := systembin.Command(context.Background(), "gunzip", "-c", "archive.gz")
	if err != nil {
		fmt.Println(err)
		return
	}
	cmd.Env = []string{"PATH=" + systembin.SearchPath()}
	cmd.Stdout = os.Stdout
	if err := cmd.Run(); err != nil {
		fmt.Println(err)
	}
}
