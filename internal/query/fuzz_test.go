package query

import (
	"strings"
	"testing"
)

// source writes a tree back as a query, so a parsed query can be parsed again.
func source(n *Node) string {
	word := func(w Word) string {
		if !w.Quoted {
			return w.Text
		}

		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(w.Text) + `"`
	}

	path := func(words []Word) string {
		parts := make([]string, len(words))
		for i, w := range words {
			parts[i] = word(w)
		}

		return strings.Join(parts, ".")
	}

	list := func(nodes []*Node, separator string) string {
		parts := make([]string, len(nodes))

		for i, child := range nodes {
			parts[i] = source(child)
			if child.Op <= OpNot {
				parts[i] = "(" + parts[i] + ")"
			}
		}

		return strings.Join(parts, separator)
	}

	switch n.Op {
	case OpAnd:
		return list(n.Children, " ")
	case OpOr:
		return list(n.Children, " OR ")
	case OpNot:
		return "NOT " + list(n.Children, "")
	case OpText:
		return word(n.Arg)
	case OpCall:
		return path(n.Member) + "(" + list(n.Children, ", ") + ")"
	}

	operators := map[Op]string{
		OpHas: ":", OpEq: "=", OpNe: "!=", OpLt: "<", OpLe: "<=", OpGt: ">", OpGe: ">=",
	}

	left, right := n.operands()
	text := path(n.Member)

	if left != nil {
		text = source(left)
	}

	text += operators[n.Op]

	if right == nil {
		return text + word(n.Arg)
	}

	if right.Op == OpCall {
		return text + source(right)
	}

	return text + "(" + source(right) + ")"
}

func FuzzParse(f *testing.F) {
	for _, tt := range loadCases(f) {
		f.Add(tt.Query)
	}

	f.Fuzz(func(t *testing.T, input string) {
		node, err := Parse(input)
		if err != nil || node == nil {
			return
		}

		again := source(node)

		// Writing the tree out adds parentheses and escapes, which may pass a limit.
		reparsed := &parser{input: []rune(again), tokens: lex([]rune(again)), depth: -MaxLength}

		second, err := reparsed.expression()
		if err != nil {
			t.Fatalf("%q parses but %q does not: %v", input, again, err)
		}

		if second.String() != node.String() {
			t.Errorf("%q is %s, but %q is %s", input, node, again, second)
		}
	})
}
