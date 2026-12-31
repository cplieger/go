package ratelimit_test

import (
	"fmt"
	"time"

	"github.com/cplieger/go/core/ratelimit"
)

func ExampleBucket() {
	b := ratelimit.NewBucket(time.Second, 2)
	now := time.Now()
	fmt.Println(b.Take(now), b.Take(now), b.Take(now), b.Take(now.Add(time.Second)))
	// Output: true true false true
}
