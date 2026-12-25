# keylock

A lock for each of many things.

```go
var titles keylock.Set[int64]

unlock, err := titles.Lock(ctx, from, to) // several at once, never in a circle: ask for all in one call
if err != nil {
	return err // only when ctx ended
}
defer unlock()
```
