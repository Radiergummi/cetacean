// Package query is the AIP-160 filter language: parsing, checking a query
// against a set of typed fields, and evaluating it.
package query

import (
	"fmt"
	"strings"
)

// Op is what a Node does with its operands.
type Op uint8

const (
	OpAnd  Op = iota // Children
	OpOr             // Children
	OpNot            // Children[0]
	OpText           // a bare literal: Arg
	OpHas            // Member : Arg
	OpEq             // =
	OpNe             // !=
	OpLt             // <
	OpLe             // <=
	OpGt             // >
	OpGe             // >=
	OpCall           // a function call: Member is its name, Children its arguments
)

var opNames = [...]string{
	OpAnd: "and", OpOr: "or", OpNot: "not", OpText: "text", OpHas: "has", OpEq: "eq",
	OpNe: "ne", OpLt: "lt", OpLe: "le", OpGt: "gt", OpGe: "ge", OpCall: "call",
}

// Word is one TEXT or STRING. Pos and End are code-point offsets into the
// input. A dotted value is one Word, and Quoted when any part of it was.
type Word struct {
	Text     string
	Quoted   bool
	Pos, End int
}

// Node is one node of a parsed query. A restriction holds a side that is a
// call or a parenthesised expression in Children, in order: the left side when
// Member is nil, the right side when a child is left over. Arg then has only
// the parentheses' span.
type Node struct {
	Op       Op
	Children []*Node
	Member   []Word // a field path, split at dots
	Arg      Word
	Pos, End int
}

// operands returns the sides of a restriction that are nodes, nil where a side
// is Member or Arg.
func (n *Node) operands() (left, right *Node) {
	rest := n.Children

	if n.Member == nil {
		left, rest = rest[0], rest[1:]
	}

	if len(rest) > 0 {
		right = rest[0]
	}

	return left, right
}

// String is the canonical form the shared cases compare.
func (n *Node) String() string {
	var b strings.Builder

	n.write(&b)

	return b.String()
}

func (n *Node) write(b *strings.Builder) {
	b.WriteByte('(')
	b.WriteString(opNames[n.Op])

	switch n.Op {
	case OpAnd, OpOr, OpNot:
		writeNodes(b, n.Children)

	case OpText:
		b.WriteByte(' ')
		n.Arg.write(b)

	case OpCall:
		b.WriteByte(' ')
		writePath(b, n.Member)
		writeNodes(b, n.Children)

	default:
		left, right := n.operands()

		b.WriteByte(' ')

		if left != nil {
			left.write(b)
		} else {
			writePath(b, n.Member)
		}

		b.WriteByte(' ')

		if right != nil {
			right.write(b)
		} else {
			n.Arg.write(b)
		}
	}

	b.WriteByte(')')
}

func writeNodes(b *strings.Builder, nodes []*Node) {
	for _, node := range nodes {
		b.WriteByte(' ')
		node.write(b)
	}
}

func writePath(b *strings.Builder, path []Word) {
	for i, word := range path {
		if i > 0 {
			b.WriteByte('.')
		}

		word.write(b)
	}
}

func (w Word) write(b *strings.Builder) {
	if w.Quoted {
		writeJSONString(b, w.Text)
	} else {
		b.WriteString(w.Text)
	}
}

// writeJSONString escapes exactly what JavaScript's JSON.stringify does, which
// encoding/json does not: it also escapes U+2028 and U+2029.
func writeJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')

	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}

	b.WriteByte('"')
}
