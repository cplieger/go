// Package textsafe classifies runes that are unsafe in untrusted text bound
// for logs, JSON or rendered output, provides shared sanitizers that
// neutralize them, and holds the HTTP header grammar a server applies to an
// untrusted request and a client to a key it sends.
//
// Untrusted upstream text eventually reaches a slog line read in a terminal, a
// JSON report or a Markdown table. Four classes of rune keep their control
// semantics on that trip and let the upstream author forge or garble what the
// operator sees:
//
//   - C0 controls and DEL: terminal escape sequences, and a raw newline that
//     splits one log record into two.
//   - C1 controls: single-rune escape introducers that encoding/json and slog's
//     JSONHandler emit raw.
//   - Unicode Bidi_Control characters, which visually reorder rendered text.
//   - U+2028 and U+2029, line terminators to JavaScript and many viewers.
//
// The classes are written as code points, never looked up in a Unicode table,
// so a Unicode upgrade cannot move the policy.
//
// [IsUnsafeMultiLine] and [IsUnsafeSingleLine] classify one rune under the two
// CR/LF policies. [Sanitize] keeps CR and LF for JSON-encoded sinks, and
// [SanitizeSingleLine] replaces them too, each unsafe rune becoming a space.
// [CapBytes], [SanitizeSingleLineBounded], the Capped pair and [Budget] bound
// the result. The [Untrusted] type applies Sanitize
// automatically in slog, fmt and every encoding.TextMarshaler-aware encoder,
// map keys included (fmt's %#v prints an ASCII-escaped constructor call
// instead, and %T and %p bypass its methods), and [Untrusted.Raw] keeps the
// exact bytes.
//
// Sanitize at the emit boundary, so comparisons and dedupe keys keep the raw
// value. Each function takes the secrets the caller knows as its last arguments
// and writes "[redacted]" in the place of every one, in whatever form JSON or a
// URL gives its characters.
//
// [SanitizeError] does the same for an error and keeps its cause.
//
// The HTTP grammar is RFC 9110's. [CheckFieldValue] and [IsToken] say what may
// stand in a header, [Challenge] renders the one a 401 needs, [IsToken68] checks a
// token68 credential, and [BearerCredential] reads the one bearer credential a
// request header presents under RFC 6750 section 2.1, refusing every other
// shape. The package does not import net/http.
//
// It is not an HTML sanitizer and does not normalize Unicode. docs/policy.md,
// docs/capping.md, docs/secrets.md, docs/untrusted.md, docs/non-goals.md and docs/bearer.md
// hold the full contract.
package textsafe
