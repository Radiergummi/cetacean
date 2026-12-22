package query

import (
	"fmt"
	"strings"
	"unicode"
)

// The most a query may hold: code points, conditions, and nested parentheses.
const (
	MaxLength     = 1000
	MaxConditions = 50
	MaxDepth      = 10
)

type parser struct {
	input      []rune
	tokens     []token
	next       int
	conditions int
	depth      int
}

// Parse reads input by AIP-160's grammar. It returns nil, nil for an empty or
// all-whitespace input.
func Parse(input string) (*Node, error) {
	runes := []rune(input)

	if len(runes) > MaxLength {
		return nil, &Error{
			Kind:    ErrLimit,
			Offset:  MaxLength,
			Length:  len(runes) - MaxLength,
			Message: fmt.Sprintf("a query holds at most %d characters", MaxLength),
		}
	}

	p := &parser{input: runes, tokens: lex(runes)}

	if p.peek().kind == tokEOF {
		return nil, nil
	}

	node, err := p.expression()
	if err != nil {
		return nil, err
	}

	if p.peek().kind != tokEOF {
		return nil, p.unexpected("the end of the query")
	}

	return node, nil
}

func (p *parser) peek() token { return p.tokens[p.next] }

// adjacent reports whether the token after the current one touches it and is
// part of what it starts.
func (p *parser) adjacent() bool {
	if p.next+1 == len(p.tokens) {
		return false
	}

	after := p.tokens[p.next+1]

	return !after.spaced && after.kind != tokEOF && after.kind != tokClose
}

func isKeyword(tok token) bool {
	return tok.kind == tokText && (tok.text == "AND" || tok.text == "OR" || tok.text == "NOT")
}

// atOperator reports whether the current token is the named logical operator.
// One with no space after it is a function's name, or a mistake.
func (p *parser) atOperator(name string) bool {
	tok := p.peek()

	return tok.kind == tokText && tok.text == name && !p.adjacent()
}

// operator takes AND or OR, which the grammar sets between spaces.
func (p *parser) operator() error {
	tok := p.peek()
	if !tok.spaced {
		return syntaxError(tok, tok.text+" needs a space before it")
	}

	p.next++

	return nil
}

func syntaxError(tok token, message string) error {
	return &Error{Offset: tok.pos, Length: tok.end - tok.pos, Message: message}
}

func (p *parser) unexpected(want string) error {
	tok := p.peek()

	switch tok.kind {
	case tokBad:
		return syntaxError(tok, tok.text)
	case tokEOF:
		return syntaxError(tok, "the query ends where "+want+" should be")
	default:
		return syntaxError(tok, fmt.Sprintf(
			"found %q where %s should be", string(p.input[tok.pos:tok.end]), want,
		))
	}
}

// expression : sequence {WS AND WS sequence}
// sequence   : factor {WS factor}
//
// Matching is exact, so both are a conjunction and one loop reads them.
func (p *parser) expression() (*Node, error) {
	var factors []*Node

	for {
		factor, err := p.factor()
		if err != nil {
			return nil, err
		}

		factors = append(factors, factor)

		if p.atOperator("AND") {
			if err := p.operator(); err != nil {
				return nil, err
			}

			continue
		}

		switch tok := p.peek(); {
		case tok.kind == tokEOF, tok.kind == tokClose, tok.kind == tokComma:
			return join(OpAnd, factors), nil
		case tok.kind == tokCompare && tok.op == OpHas && !tok.spaced:
			return nil, p.colonInValue(factor)
		case tok.kind == tokDot, tok.kind == tokCompare:
			return nil, p.unexpected("the next condition")
		case !tok.spaced && tok.kind != tokBad:
			return nil, syntaxError(tok, "conditions need a space between them")
		}
	}
}

// colonInValue refuses the second colon of one like image:nginx:1.25.
func (p *parser) colonInValue(before *Node) error {
	tok := p.peek()

	for before.Op == OpAnd || before.Op == OpOr || before.Op == OpNot {
		before = before.Children[len(before.Children)-1]
	}

	start := before.Arg.Pos
	if before.Arg.Quoted || before.Arg.End != tok.pos {
		return p.unexpected("the next condition")
	}

	end := tok.end
	for end < len(p.input) && !unicode.IsSpace(p.input[end]) &&
		!strings.ContainsRune(`()"'`, p.input[end]) {
		end++
	}

	return syntaxError(tok, fmt.Sprintf(
		"a value holding a colon needs quotes: %q", string(p.input[start:end]),
	))
}

// factor : term {WS OR WS term}
func (p *parser) factor() (*Node, error) {
	var terms []*Node

	for {
		term, err := p.term()
		if err != nil {
			return nil, err
		}

		terms = append(terms, term)

		if !p.atOperator("OR") {
			return join(OpOr, terms), nil
		}

		if err := p.operator(); err != nil {
			return nil, err
		}
	}
}

// join flattens nested nodes of the same operator into one.
func join(op Op, nodes []*Node) *Node {
	if len(nodes) == 1 {
		return nodes[0]
	}

	joined := &Node{Op: op, Pos: nodes[0].Pos, End: nodes[len(nodes)-1].End}

	for _, node := range nodes {
		if node.Op == op {
			joined.Children = append(joined.Children, node.Children...)
		} else {
			joined.Children = append(joined.Children, node)
		}
	}

	return joined
}

// term : [(NOT WS | MINUS)] simple
func (p *parser) term() (*Node, error) {
	start := p.peek()

	switch {
	case p.atOperator("NOT"):
		p.next++

	case start.kind == tokText && start.text[0] == '-':
		if err := p.minus(); err != nil {
			return nil, err
		}

	default:
		return p.simple()
	}

	operand, err := p.simple()
	if err != nil {
		return nil, err
	}

	return &Node{
		Op: OpNot, Children: []*Node{operand}, Pos: start.pos, End: operand.End,
	}, nil
}

// minus takes the sign off the current word, which the lexer reads as part of
// it because a "-" anywhere but at the start of a term is a character.
func (p *parser) minus() error {
	tok := &p.tokens[p.next]
	tok.pos++
	tok.text = tok.text[1:]

	if tok.text != "" {
		return nil
	}

	if !p.adjacent() {
		return syntaxError(token{pos: tok.pos - 1, end: tok.pos},
			`"-" needs a condition right after it; quote "-" to search for it`)
	}

	p.next++

	return nil
}

// simple : restriction | composite
func (p *parser) simple() (*Node, error) {
	if p.peek().kind == tokOpen {
		return p.composite()
	}

	return p.restriction()
}

// composite : LPAREN expression RPAREN
func (p *parser) composite() (*Node, error) {
	if err := p.open(); err != nil {
		return nil, err
	}

	node, err := p.expression()
	if err != nil {
		return nil, err
	}

	if _, err := p.close(); err != nil {
		return nil, err
	}

	return node, nil
}

func (p *parser) open() error {
	tok := p.peek()

	p.next++
	p.depth++

	if p.depth > MaxDepth {
		return &Error{
			Kind: ErrLimit, Offset: tok.pos, Length: 1,
			Message: fmt.Sprintf("a query nests at most %d levels of parentheses", MaxDepth),
		}
	}

	return nil
}

func (p *parser) close() (token, error) {
	tok := p.peek()
	if tok.kind != tokClose {
		return tok, p.unexpected(`")"`)
	}

	p.next++
	p.depth--

	return tok, nil
}

// restriction : comparable [comparator arg]
func (p *parser) restriction() (*Node, error) {
	start := p.peek()

	path, call, err := p.comparable("a condition")
	if err != nil {
		return nil, err
	}

	p.conditions++

	if p.conditions > MaxConditions {
		return nil, &Error{
			Kind: ErrLimit, Offset: start.pos, Length: start.end - start.pos,
			Message: fmt.Sprintf("a query holds at most %d conditions", MaxConditions),
		}
	}

	comparator := p.peek()
	if comparator.kind != tokCompare {
		if call != nil {
			return call, nil
		}

		return p.literal(path), nil
	}

	p.next++

	node := &Node{Op: comparator.op, Member: path, Pos: start.pos}
	if call != nil {
		node.Children = append(node.Children, call)
	}

	if open := p.peek(); open.kind == tokOpen {
		argument, err := p.composite()
		if err != nil {
			return nil, err
		}

		node.Children = append(node.Children, argument)
		node.End = p.tokens[p.next-1].end
		node.Arg = Word{Pos: open.pos, End: node.End}

		return node, nil
	}

	path, call, err = p.comparable("a value")
	if err != nil {
		return nil, err
	}

	if call != nil {
		node.Children = append(node.Children, call)
		node.End = call.End
	} else {
		node.Arg = p.value(path)
		node.End = node.Arg.End
	}

	return node, nil
}

func (p *parser) literal(path []Word) *Node {
	word := p.value(path)

	return &Node{Op: OpText, Arg: word, Pos: word.Pos, End: word.End}
}

// value reads a path back as the one value it is outside a member's place.
func (p *parser) value(path []Word) Word {
	texts := make([]string, len(path))
	word := Word{Pos: path[0].Pos, End: path[len(path)-1].End}

	for i, part := range path {
		texts[i] = part.Text
		word.Quoted = word.Quoted || part.Quoted
	}

	word.Text = strings.Join(texts, ".")

	return word
}

// comparable : member | function
// member     : value {DOT field}
// function   : name {DOT name} LPAREN [argList] RPAREN
// A keyword may start a function's name but not a member.
func (p *parser) comparable(want string) ([]Word, *Node, error) {
	first := p.peek()
	touching := p.adjacent()
	quoted := false

	var path []Word

	for {
		tok := p.peek()
		if tok.kind != tokText && tok.kind != tokString || len(path) > 0 && tok.spaced {
			return nil, nil, p.unexpected(want)
		}

		quoted = quoted || tok.kind == tokString
		path = append(path, Word{
			Text: tok.text, Quoted: tok.kind == tokString, Pos: tok.pos, End: tok.end,
		})
		p.next++

		if after := p.peek(); after.kind != tokDot || after.spaced {
			break
		}

		p.next++
		want = `a name after "."`
	}

	if after := p.peek(); after.kind == tokOpen && !after.spaced && !quoted {
		call, err := p.call(path)

		return nil, call, err
	}

	if isKeyword(first) {
		message := fmt.Sprintf("quote %q to use it as a value", first.text)
		if touching {
			message += ", or put a space after it"
		}

		return nil, nil, syntaxError(first, message)
	}

	return path, nil, nil
}

// argList : arg {COMMA arg}
// arg     : comparable | composite
func (p *parser) call(name []Word) (*Node, error) {
	node := &Node{Op: OpCall, Member: name, Pos: name[0].Pos}

	if err := p.open(); err != nil {
		return nil, err
	}

	for p.peek().kind != tokClose || len(node.Children) > 0 {
		argument, err := p.argument()
		if err != nil {
			return nil, err
		}

		node.Children = append(node.Children, argument)

		if p.peek().kind != tokComma {
			break
		}

		p.next++
	}

	if p.peek().kind != tokClose && isKeyword(token{kind: tokText, text: name[0].Text}) {
		return nil, syntaxError(p.peek(), fmt.Sprintf(
			"%s( calls a function; put a space after %[1]s", name[0].Text,
		))
	}

	end, err := p.close()
	node.End = end.end

	return node, err
}

func (p *parser) argument() (*Node, error) {
	if p.peek().kind == tokOpen {
		return p.composite()
	}

	path, call, err := p.comparable("an argument")
	if err != nil || call != nil {
		return call, err
	}

	return p.literal(path), nil
}
