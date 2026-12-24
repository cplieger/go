# jsonx

For JSON from another program, beside Go's own `encoding/json/v2`: a limit on the number of values and names, and whole numbers that come as text or not at all.

```go
var page struct {
	Items []struct {
		ID   jsonx.Int      `json:"id"`   // 12, 12.0, "12", "" or null; anything else is an error
		Year jsonx.LooseInt `json:"year"` // anything else is 0
	} `json:"items"`
}
err := jsonx.Unmarshal(body, &page, 100_000) // ErrTooMany above that
```

For everything else use `encoding/json/v2`: it refuses a name that stands twice, broken text and anything after the document, and `json.RejectUnknownMembers(true)` refuses unknown names. An app's own files and calls need nothing from here.
