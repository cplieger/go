package launch_test

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"

	"github.com/cplieger/go/kirocli/launch"
)

// A program that starts kiro-cli and is its launcher too.
func Example() {
	if launch.Requested(os.Environ()) {
		err := launch.Exec(os.Environ(), os.Args, func(f launch.Fallback) { fmt.Fprintln(os.Stderr, f) })
		log.Fatal(err)
	}

	const kiro = "/usr/local/bin/kiro-cli"
	program, err := os.Open(kiro)
	if err != nil {
		log.Fatal(err)
	}
	hash, err := launch.NodeHash(program)
	_ = program.Close()
	if err != nil {
		log.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	cmd := exec.Command(kiro, "acp")
	cmd.Env = os.Environ()
	overlay, err := launch.Config{NodeHash: hash, HeapMiB: 2048}.Overlay(cmd.Env, self)
	switch {
	case errors.Is(err, launch.ErrOverridden):
		log.Print(err)
	case err != nil:
		log.Fatal(err)
	}
	cmd.Env = append(cmd.Env, overlay...)
	if err := cmd.Run(); err != nil {
		log.Fatal(err)
	}
}

func ExampleConfig_Overlay() {
	c := launch.Config{NodeHash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", HeapMiB: 2048}
	_, err := c.Overlay([]string{"KIRO_KAS_NODE_PATH=/opt/node"}, "/app/myapp")
	fmt.Println(err)
	// Output:
	// kirocli: the environment already chooses kiro-cli's engine: KIRO_KAS_NODE_PATH is set
}
