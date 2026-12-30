package textsafe

import (
	"io"
	"math"
)

// ReadCapped reads a text of at most n bytes, marker included, from r. It is what
// SanitizeCapped gives for all that r holds: a secret that begins within the cap is
// taken out whole, however it is spelled, and cut reports that the text goes on. It
// reads past n at most twice as far as a secret can reach, and one byte, so an endless
// r costs no more.
//
// Use it in place of an io.LimitReader before one of the other functions. The limit of
// that reader can cut a secret in two, and half a secret is not found.
//
// A read that fails gives no text with its error, since its last bytes can be half a
// secret too. Take the text to one line with SanitizeSingleLine where the sink needs it.
func ReadCapped(r io.Reader, n int, marker Marker, secrets ...string) (text string, cut bool, err error) {
	known := newSecrets(secrets)
	past := int64(known.reach)*2 + 1 // head looks as far, and one byte tells that there is more
	raw, err := io.ReadAll(io.LimitReader(r, min(int64(max(n, 0)), math.MaxInt64-past)+past))
	if err != nil {
		return "", false, err
	}
	text, cut = SanitizeCapped(string(raw), n, marker, secrets...)
	return text, cut, nil
}
