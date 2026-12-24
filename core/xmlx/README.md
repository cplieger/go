# xmlx

XML in UTF-8 from another program, such as a feed, with a limit on the number of elements and attributes, and without DOCTYPE.

```go
err := xmlx.Unmarshal(body, &feed, 50_000) // ErrTooMany above that
```
