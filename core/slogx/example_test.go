package slogx_test

import (
	"fmt"
	"log/slog"

	"github.com/cplieger/go/core/slogx"
)

func ExampleParseLevel() {
	lvl, ok := slogx.ParseLevel("warning", slog.LevelInfo)
	fmt.Println(lvl, ok)

	_, ok = slogx.ParseLevel("banana", slog.LevelInfo)
	fmt.Println(ok)
	// Output:
	// WARN true
	// false
}

func ExampleParseFormat() {
	fmt.Println(slogx.ParseFormat("TEXT"))
	fmt.Println(slogx.ParseFormat("")) // not set
	fmt.Println(slogx.ParseFormat("yaml"))
	// Output:
	// text true
	// json true
	// json false
}
