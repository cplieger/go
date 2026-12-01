package envx

import (
	"os"
	"testing"
)

// mapLookup is an injected environment over m, shaped like os.LookupEnv.
func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

// unsetEnv removes key from the process environment for the test's duration;
// t.Setenv first records the previous state so the cleanup restores it.
func unsetEnv(t *testing.T, key string) {
	t.Helper()
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
}
