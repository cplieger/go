package ratelimit_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/cplieger/go/ratelimit"
)

func Example() {
	cfg := ratelimit.DefaultConfig()
	cfg.Account = ratelimit.Rate{Limit: 2, Window: time.Hour}
	limiter, err := ratelimit.New(context.Background(), cfg)
	if err != nil {
		panic(err)
	}
	defer limiter.Shutdown(context.Background())

	client := ratelimit.IPKey(netip.MustParseAddr("192.0.2.1"))
	for range 3 {
		r, err := limiter.Attempt(ratelimit.Attempt{IP: client, Account: ratelimit.AccountKey("alice")})
		if refused, ok := errors.AsType[*ratelimit.RefusedError](err); ok {
			fmt.Println("refused on", refused.Dimension)
			continue
		}
		if err != nil {
			panic(err)
		}
		r.Fail() // the password was wrong
		fmt.Println("checked the password")
	}
	// Output:
	// checked the password
	// checked the password
	// refused on account
}

func ExampleBucket() {
	b := ratelimit.NewBucket(time.Second, 2)
	now := time.Now()
	fmt.Println(b.Take(now), b.Take(now), b.Take(now), b.Take(now.Add(time.Second)))
	// Output: true true false true
}
