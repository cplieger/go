# keylock

A lock for each of many things.

```go
var titles keylock.Set[int64]

unlock, err := titles.Lock(ctx, from, to) // several at once, never in a circle
if err != nil {
	return err // only when ctx ended
}
defer unlock()
```
