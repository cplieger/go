package alertrules

import (
	"fmt"
	"strconv"
	"strings"
)

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokIdent
	tokString
	// tokNumber is a number or a duration: a digit and the letters, digits
	// and dots after it.
	tokNumber
	tokOp
)

type token struct {
	text string
	kind tokenKind
	pos  int
}

// twoCharOps are the operators of two characters, matched before one.
var twoCharOps = []string{"|=", "|~", "!=", "!~", "=~", "==", ">=", "<="}

const oneCharOps = "|=><(){}[],+-*/%^"

// lex splits a LogQL expression into tokens. A string is unquoted: a
// double-quoted one by Go's rules, a backquoted one as written.
func lex(s string) ([]token, error) {
	var out []token
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '"' || c == '`':
			end, text, err := lexString(s, i)
			if err != nil {
				return nil, err
			}
			out = append(out, token{kind: tokString, text: text, pos: i})
			i = end
		case isIdentStart(c):
			j := wordEnd(s, i, false)
			out = append(out, token{kind: tokIdent, text: s[i:j], pos: i})
			i = j
		case isDigit(c) || c == '.' && i+1 < len(s) && isDigit(s[i+1]):
			j := wordEnd(s, i, true)
			out = append(out, token{kind: tokNumber, text: s[i:j], pos: i})
			i = j
		default:
			op, ok := lexOp(s[i:])
			if !ok {
				return nil, fmt.Errorf("unexpected character %q at offset %d", c, i)
			}
			out = append(out, token{kind: tokOp, text: op, pos: i})
			i += len(op)
		}
	}
	return append(out, token{kind: tokEOF, pos: len(s)}), nil
}

// wordEnd is the end of the name or number starting at i: letters,
// digits and underscores, and dots in a number.
func wordEnd(s string, i int, number bool) int {
	j := i + 1
	for j < len(s) && (isIdentStart(s[j]) || isDigit(s[j]) || number && s[j] == '.') {
		j++
	}
	return j
}

func lexString(s string, i int) (end int, text string, err error) {
	quote := s[i]
	j := i + 1
	for j < len(s) && s[j] != quote {
		if quote == '"' && s[j] == '\\' {
			j++
		}
		j++
	}
	if j >= len(s) {
		return 0, "", fmt.Errorf("unterminated string at offset %d", i)
	}
	if quote == '`' {
		return j + 1, s[i+1 : j], nil
	}
	text, err = strconv.Unquote(s[i : j+1])
	if err != nil {
		return 0, "", fmt.Errorf("string at offset %d: %w", i, err)
	}
	return j + 1, text, nil
}

func lexOp(s string) (string, bool) {
	for _, op := range twoCharOps {
		if strings.HasPrefix(s, op) {
			return op, true
		}
	}
	if strings.IndexByte(oneCharOps, s[0]) >= 0 {
		return s[:1], true
	}
	return "", false
}

func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
