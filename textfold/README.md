# textfold

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/textfold.svg)](https://pkg.go.dev/github.com/cplieger/go/textfold) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=textfold%2Fgo.mod)](https://github.com/cplieger/go/blob/main/textfold/go.mod)

textfold writes a text without case and accents, so that a search in your Go app finds "Pokémon" when somebody types "pokemon". It leaves alone what would make another word in Japanese, Russian or Thai.

It replaces `strings.ToLower` in a search, and the recipe that drops every accent mark, which turns "パン" (bread) into "ハン". It uses `golang.org/x/text` for Unicode's tables and nothing else, and is licensed under Apache-2.0.

## Why use it

- Case goes, with both forms of the small Greek sigma as one.
- Accents go from Latin and Greek letters: "Čapek" is "capek", and "Việt Nam" is "viet nam".
- Characters that few keyboards have become what people type for them. "coeur" finds "Cœur", "wolyn" finds "Wołyń", "strasse" finds "Straße", and every kind of dash is "-".
- Marks that people leave out go in other scripts too: the vowel signs of Hebrew and Arabic, and in Russian the stress and the dots of "ё". A mark that makes another letter stays. "が" is not "か", and "й" is not "и".
- Characters that nobody sees go, such as a soft hyphen, a sign of direction or the one that makes a "❤" red.
- Wide, narrow and joined forms become the usual ones: "Ｆａｔｅ" is "fate", and "ﬁlm" is "film".
- The apostrophe goes, since nobody types it in a search. "oceans" finds "Ocean's Eleven".
- One text has one fold, however its accents were typed. A fold can be stored: the rules stay the same for a major version.

Use `strings.EqualFold` if you compare two names and an accent has to count.

## Install

```sh
go get github.com/cplieger/go/textfold@latest
```

## Usage

Fold both sides and look for one in the other:

```go
q := textfold.Fold(typed)
if q != "" && strings.Contains(textfold.Fold(title), q) {
	// typed "pokemon", title "Pokémon: The First Movie"
}
```

Look for an empty fold first. An apostrophe alone folds to nothing, and nothing stands in every text, also for SQLite's `instr`.

Keep the fold beside the text when a database does the search, and fold what is typed before the query. In SQLite, compare with `instr` and not with `LIKE`, where a typed `%` or `_` finds everything:

```sql
SELECT title FROM films WHERE instr(title_folded, ?) > 0
```

Unicode's tables come with the Go version and the `golang.org/x/text` you build with. A new version of them brings new characters, and in rare cases it corrects an old one. A stored fold of such a text can then differ from a new one, and a search misses it until the text is folded anew.

## API

- `Fold(s)` gives the text as a search compares it. It never fails: what is no UTF-8 becomes U+FFFD. A plain ASCII text with nothing to change comes back as it is, without a copy.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/textfold).

## Unsupported by design

- "ä" is "a" and not "ae", as in every language but German.
- textfold does not write one script in another: "tokyo" does not find "東京".
- It does not split words, rank hits or forgive a typing mistake.
- It has no rules for one language alone. In Turkish "ı" and "i" are two letters, and here they are one. The half-space of Persian goes like every character that nobody sees, so a query with a full space in its place does not find the word.
- A fold is for comparing. Show people the text itself.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply. Apps store folds, so a pair in `TestFold` changes only with a new major version.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
