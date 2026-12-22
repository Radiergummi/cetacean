package query

import (
	"strings"
	"unicode"
)

type tokenKind uint8

const (
	tokEOF tokenKind = iota
	tokText
	tokString
	tokDot
	tokOpen
	tokClose
	tokComma
	tokCompare
	tokBad // text is the message to refuse it with
)

type token struct {
	kind     tokenKind
	text     string
	op       Op   // tokCompare only
	spaced   bool // whitespace, or the start of the input, comes before it
	pos, end int
}

const reserved = `'".(),:=<>!`

func isWord(r rune) bool {
	return !unicode.IsSpace(r) && !strings.ContainsRune(reserved, r)
}

// lex never fails: what it cannot read becomes a tokBad, so the parser reports
// whichever problem comes first in the input.
func lex(input []rune) []token {
	var tokens []token

	for pos := 0; ; {
		start := pos
		for pos < len(input) && unicode.IsSpace(input[pos]) {
			pos++
		}

		tok := token{pos: pos, spaced: pos > start || pos == 0}

		if pos == len(input) {
			tok.end = pos

			return append(tokens, tok)
		}

		tok.read(input)
		tokens = append(tokens, tok)
		pos = tok.end
	}
}

// read fills in the token starting at t.pos.
func (t *token) read(input []rune) {
	t.end = t.pos + 1

	equals := t.end < len(input) && input[t.end] == '='

	compare := func(plain, withEquals Op) {
		t.kind, t.op = tokCompare, plain

		if equals {
			t.op = withEquals
			t.end++
		}
	}

	switch r := input[t.pos]; r {
	case '\'', '"':
		t.readString(input)
	case '.':
		t.kind = tokDot
	case '(':
		t.kind = tokOpen
	case ')':
		t.kind = tokClose
	case ',':
		t.kind = tokComma
	case ':':
		t.kind, t.op = tokCompare, OpHas
	case '=':
		t.kind, t.op = tokCompare, OpEq
	case '<':
		compare(OpLt, OpLe)
	case '>':
		compare(OpGt, OpGe)
	case '!':
		if equals {
			compare(OpNe, OpNe)
		} else {
			t.kind, t.text = tokBad, `"!" needs a "=" after it; to negate, use "-" or NOT`
		}
	default:
		for t.end < len(input) && isWord(input[t.end]) {
			t.end++
		}

		t.kind, t.text = tokText, string(input[t.pos:t.end])
	}
}

func (t *token) readString(input []rune) {
	var text strings.Builder

	quote := input[t.pos]

	for ; t.end < len(input); t.end++ {
		r := input[t.end]

		if r == quote {
			t.kind, t.text = tokString, text.String()
			t.end++

			return
		}

		if r == '\\' && t.end+1 < len(input) {
			t.end++
			r = input[t.end]
		}

		text.WriteRune(r)
	}

	t.kind, t.text = tokBad, "this string has no closing quote"
}
