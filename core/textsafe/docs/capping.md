# Bounding sanitized text

This page covers textsafe's byte caps, for a developer putting a size limit on untrusted text. It says which function to pick and what each one promises.

## Cap after sanitizing

Sanitizing can grow a string, because each invalid UTF-8 byte becomes the three-byte U+FFFD. So a byte cap belongs after sanitizing.

A plain `s[:n]` can then split a multi-byte rune. The partial rune left at the end has raw 0x80-0x9F bytes, which a terminal that does not decode UTF-8 reads as C1 escape introducers, the class the sanitizer just removed. `CapBytes` cuts on a rune boundary instead:

```go
body := textsafe.CapBytes(textsafe.Sanitize(raw), maxBodyBytes)
```

For valid UTF-8, such as any sanitizer output, `CapBytes` drops at most three bytes below the cap and returns a valid UTF-8 prefix. A cap of zero or less returns `""`.

## Keep the tail

When the identifying part of a value sits at its end, such as a file name in a path or the last lines of a log, `CapBytesTail` keeps the last bytes instead:

```go
tail := "..." + textsafe.CapBytesTail(textsafe.Sanitize(raw), maxBodyBytes)
```

If the cut would land inside a multi-byte rune, `CapBytesTail` drops that partial rune and starts at the next whole one. The result stays within the cap, and it never starts with the U+FFFD that `encoding/json` writes for a partial rune. The cut is rune-safe, not grapheme-safe, so it may fall between a base rune and its combining mark. A marker in front of the tail is yours to add. A cap of zero or less returns `""`.

## A marked log attribute

`SanitizeSingleLineBounded` covers the common log attribute: one line, at most `n` bytes, and `...` at its end where it was cut. `SanitizeBounded` is the same for a sink that keeps CR and LF.

```go
slog.Warn("upstream rejected request",
    "reason", textsafe.SanitizeSingleLineBounded(upstreamErr.Error(), 200))
```

A value within the cap comes back with no marker. A value can also end in `...` on its own, so the marker does not prove a cut. When you need to know, or want another marker, use one of the functions in the next section. A cap below three bytes leaves the marker out, and a cap of zero or less gives `""`.

## A hard size limit

Some caps are real limits, such as a record stored under a write limit, a payload under a vendor byte cap or a fixed-width column. For those, `SanitizeCapped` keeps CR and LF for a JSON sink and `SanitizeSingleLineCapped` replaces them. Both take the marker from you and count it inside the cap, so the text never exceeds `max(n, 0)` bytes. Both also return whether they cut:

```go
attr, cut := textsafe.SanitizeSingleLineCapped(key, maxLoggedKeyBytes, "...")
slog.Warn("unknown upstream keys", "key", attr, "key_truncated", cut)
```

`cut` is true exactly when bytes were dropped (see [Bounding the work](#bounding-the-work) for the order). It says nothing about whether sanitizing rewrote a rune. A cap too small to hold the marker drops the marker rather than writing part of it, and `cut` still reports the cut. An empty marker caps silently. An empty input returns `""` and `false` under any cap.

The marker is written as given and never sanitized. Build it from your program's own text, not from untrusted input.

## Bounding the work

When the caller does not control a value's size, such as an upstream response field, an error message that quotes one or a file name, the bound has to cover the work too. Walking a multi-megabyte value with `strings.Map` in a memory-limited process is a work-amplification denial of service ([CWE-400](https://cwe.mitre.org/data/definitions/400.html)), whatever the output cap is.

So `SanitizeCapped` and `SanitizeSingleLineCapped` apply the cap ahead of the sanitizer. They cut the raw bytes on a rune boundary first, sanitize only that chunk, cap again if sanitizing grew it, and count your marker inside the cap. A huge value costs no more work than a short one.

For a valid UTF-8 value with no unsafe rune, that gives the same bytes and the same `cut` as sanitizing the whole value and then capping. The two orders differ in two cases. When a value over the cap holds multi-byte unsafe runes, each one shrinks to a one-byte space, so the value can keep fewer bytes, and it is cut and marked even when its sanitized form would have fit. An invalid UTF-8 value can keep fewer bytes, when the raw cut backs off over a stray continuation byte before the sanitizer turns it into U+FFFD. The mark is honest in both cases, because bytes really were dropped before sanitizing.

With secrets both read further behind the cap, as [Taking a known secret out of a text](secrets.md) says. The cap counts what comes out, with each secret replaced by its mark.

## Several values under one budget

A `Budget` shares one byte budget across several untrusted values and reports one truncation fact for all of them. Joining the values first and capping afterwards would hold the whole untrusted aggregate in memory before the bound applies.

```go
b := textsafe.NewBudget(maxAttrBytes, "...")
for i, group := range upstream.Groups {
    if i > 0 && !b.Write(", ") {
        break
    }
    if !b.Write(group) { // false once anything has been dropped
        break
    }
}
attr, cut := b.Result()
slog.Warn("better release available", "groups", attr, "groups_truncated", cut)
```

- Each `Write` caps its value before sanitizing it, like `SanitizeCapped`. `NewBudget` keeps CR and LF, and `NewSingleLineBudget` replaces them.
- Separators go through `Write` too, so a hostile number of values cannot grow the attribute past the budget either.
- `Write` returns false once anything has been dropped. It does not report whether room is left. Keep writing until a write returns false, because the refused write is what records the cut. If you stopped when the budget was full, the skipped values would be lost and `Result` would report no cut.
- After a cut, later writes add nothing, and a non-empty write is refused whole. A write of `""` never records a cut.
- `Result` adds the marker once, inside the budget, so the text never exceeds `max(n, 0)` bytes. It does not spend the budget, so calling it twice returns the same pair.
- Create a `Budget` with `NewBudget` or `NewSingleLineBudget`. The zero value has no budget and treats every write as a cut. Do not copy a `Budget` after its first write, and do not share one between goroutines.
