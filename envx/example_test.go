package envx_test

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/cplieger/go/envx/v3"
)

func Example() {
	os.Setenv("APP_LISTEN", ":9090")
	os.Setenv("APP_DEBUG", "yes")
	defer os.Unsetenv("APP_LISTEN")
	defer os.Unsetenv("APP_DEBUG")

	// String takes no fallback, so there is no argument order to get wrong;
	// cmp.Or composes the default, and treats an empty value as absent
	// exactly as the parsing getters do.
	addr := cmp.Or(envx.String("APP_LISTEN"), ":8080")
	debug := envx.Bool("APP_DEBUG", false)
	interval := envx.Duration("APP_INTERVAL", 6*time.Hour)

	fmt.Println(addr, debug, interval)
	// Output: :9090 true 6h0m0s
}

func ExampleRequire() {
	// Collect every missing variable, then fail once.
	var missing []error
	if _, err := envx.Require("APP_TOKEN_UNSET_A"); err != nil {
		missing = append(missing, err)
	}
	if _, err := envx.Require("APP_TOKEN_UNSET_B"); err != nil {
		missing = append(missing, err)
	}
	fmt.Println(len(missing), "missing")
	// Output: 2 missing
}

func ExampleSource() {
	// The testable-main shape: main hands run its real environment
	// (run(os.Args, os.LookupEnv)), tests hand it a fake. Source adopts the
	// injected lookup without giving that seam up; the zero Source reads the
	// process environment.
	run := func(lookupenv func(string) (string, bool)) (int, time.Duration) {
		env := envx.Source{Lookup: lookupenv}
		return env.Int("APP_RETRIES", 3), env.Duration("APP_INTERVAL", 6*time.Hour)
	}

	fake := map[string]string{"APP_RETRIES": "5"}
	retries, interval := run(func(name string) (string, bool) { v, ok := fake[name]; return v, ok })
	fmt.Println(retries, interval)
	// Output: 5 6h0m0s
}

func ExampleSource_Secret() {
	// Compose writes AUTH_TOKEN_FILE="" for an unset ${TOKEN_PATH}. The secret
	// calls refuse it rather than read AUTH_TOKEN, so a broken mount cannot
	// start the app on a fallback.
	fake := map[string]string{"AUTH_TOKEN": "fallback", "AUTH_TOKEN_FILE": ""}
	env := envx.Source{Lookup: func(name string) (string, bool) { v, ok := fake[name]; return v, ok }}

	_, err := env.Secret("AUTH_TOKEN")
	fmt.Println(errors.Is(err, envx.ErrBlankSecretFilePath))
	fmt.Println(err)
	// Output:
	// true
	// secret AUTH_TOKEN from AUTH_TOKEN_FILE: secret file path is blank; set AUTH_TOKEN_FILE to the secret file's path, or unset it to use AUTH_TOKEN
}
