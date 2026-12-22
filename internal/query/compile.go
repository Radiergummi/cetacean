package query

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type truth uint8

const (
	isFalse truth = iota
	isUnknown
	isTrue
)

func truthOf(b bool) truth {
	if b {
		return isTrue
	}

	return isFalse
}

// Predicate is a compiled query. The zero value matches everything.
type Predicate[T any] struct {
	eval func(T) truth
}

// Match reports whether the query is true or unknown for item.
func (p Predicate[T]) Match(item T) bool {
	return p.eval == nil || p.eval(item) != isFalse
}

// Compile parses input and checks it against set. An empty input compiles to a
// predicate that matches everything.
func Compile[T any](input string, set Set[T]) (Predicate[T], error) {
	node, err := parsed.parse(input)
	if err != nil || node == nil {
		return Predicate[T]{}, err
	}

	eval, err := set.compile(node)

	return Predicate[T]{eval: eval}, err
}

func (s Set[T]) compile(n *Node) (func(T) truth, error) {
	switch n.Op {
	case OpAnd, OpOr:
		return s.compileAll(n)

	case OpNot:
		operand, err := s.compile(n.Children[0])
		if err != nil {
			return nil, err
		}

		return func(item T) truth { return isTrue - operand(item) }, nil

	case OpText:
		return s.compileText(n)

	case OpCall:
		return nil, functionError(n)

	default:
		return s.compileRestriction(n)
	}
}

// compileAll folds with the least truth for AND and the greatest for OR, which
// is three-valued logic when unknown sits between false and true.
func (s Set[T]) compileAll(n *Node) (func(T) truth, error) {
	operands := make([]func(T) truth, len(n.Children))

	for i, child := range n.Children {
		operand, err := s.compile(child)
		if err != nil {
			return nil, err
		}

		operands[i] = operand
	}

	start, stop, pick := isTrue, isFalse, minTruth
	if n.Op == OpOr {
		start, stop, pick = isFalse, isTrue, maxTruth
	}

	return func(item T) truth {
		result := start

		for _, operand := range operands {
			if result = pick(result, operand(item)); result == stop {
				break
			}
		}

		return result
	}, nil
}

func minTruth(a, b truth) truth { return min(a, b) }
func maxTruth(a, b truth) truth { return max(a, b) }

func (s Set[T]) compileText(n *Node) (func(T) truth, error) {
	if s.freeText == nil {
		return nil, wordError(ErrOperator, n.Arg, "a bare word is not searched here; name a field")
	}

	word := strings.ToLower(n.Arg.Text)

	return func(item T) truth { return truthOf(s.freeText(item, word)) }, nil
}

func (s Set[T]) compileRestriction(n *Node) (func(T) truth, error) {
	left, right := n.operands()
	if left != nil {
		return nil, functionError(left)
	}

	field, ok := s.fields[n.Member[0].Text]
	if !ok || len(n.Member) > 1 && field.Kind != Map {
		return nil, s.unknownField(n)
	}

	switch {
	case right != nil && right.Op == OpCall:
		return nil, functionError(right)

	case right != nil:
		return nil, wordError(ErrValue, n.Arg, fmt.Sprintf(
			`%s takes one value at a time; write "%[1]s:a OR %[1]s:b"`, field.Name,
		))
	}

	test, err := field.test(n)
	if err != nil {
		return nil, err
	}

	get := field.Get

	return func(item T) truth {
		value := get(item)
		if value.unknown {
			return isUnknown
		}

		return truthOf(test(value))
	}, nil
}

// test compiles the operator and value of a restriction on this field.
func (f Field[T]) test(n *Node) (func(Value) bool, error) {
	if !f.allows(n) {
		return nil, f.operatorError(n)
	}

	test, err := f.testEqual(n)
	if err != nil || n.Op != OpNe {
		return test, err
	}

	// A key the item lacks is no match for != either, as AIP-160 asks.
	if f.Kind == Map {
		key := memberKey(n)

		return func(v Value) bool { return hasKey(v.entries, key) && !test(v) }, nil
	}

	return func(v Value) bool { return !test(v) }, nil
}

func (f Field[T]) allows(n *Node) bool {
	switch n.Op {
	case OpHas:
		return f.Kind != Time
	case OpEq, OpNe:
		return f.Kind != List && (f.Kind != Map || len(n.Member) > 1)
	default:
		return f.Kind == Number || f.Kind == Time
	}
}

// testEqual reads OpNe as OpEq; test negates it.
func (f Field[T]) testEqual(n *Node) (func(Value) bool, error) {
	arg := strings.ToLower(n.Arg.Text)
	present := n.Op == OpHas && arg == "*" && !n.Arg.Quoted

	switch f.Kind {
	case Keyword:
		if !containsText(f.Values, arg) {
			return nil, wordError(ErrValue, n.Arg, fmt.Sprintf(
				"%q is not a %s; use one of %s", n.Arg.Text, f.Name, strings.Join(f.Values, ", "),
			))
		}

		return func(v Value) bool { return strings.ToLower(v.text) == arg }, nil

	case Number:
		want, err := strconv.ParseInt(arg, 10, 64)
		if err != nil {
			return nil, wordError(ErrValue, n.Arg, fmt.Sprintf(
				"%q is a number; %q is not a whole number", f.Name, n.Arg.Text,
			))
		}

		return func(v Value) bool { return ordered(n.Op, cmp.Compare(v.number, want)) }, nil

	case Time:
		want, err := parseTime(n.Arg.Text)
		if err != nil {
			return nil, wordError(ErrValue, n.Arg, fmt.Sprintf(
				`%q is a time; write a date such as 2026-11-01 or a quoted RFC 3339 timestamp`,
				f.Name,
			))
		}

		return func(v Value) bool { return ordered(n.Op, v.time.Compare(want)) }, nil

	case Bool:
		if arg != "true" && arg != "false" {
			return nil, wordError(ErrValue, n.Arg, fmt.Sprintf("%q is true or false", f.Name))
		}

		return func(v Value) bool { return v.flag == (arg == "true") }, nil

	case List:
		if present {
			return func(v Value) bool { return len(v.items) > 0 }, nil
		}

		return func(v Value) bool { return containsText(v.items, arg) }, nil

	case Map:
		return mapTest(n, arg, present), nil

	case Ref:
		if present {
			return func(v Value) bool { return v.text != "" || v.id != "" }, nil
		}

		name := textTest(n)

		return func(v Value) bool {
			return v.text != "" && name(v.text) || strings.ToLower(v.id) == arg
		}, nil

	default:
		if present {
			return func(v Value) bool { return v.text != "" }, nil
		}

		name := textTest(n)

		return func(v Value) bool { return name(v.text) }, nil
	}
}

func containsText(items []string, want string) bool {
	return slices.ContainsFunc(items, func(s string) bool { return strings.ToLower(s) == want })
}

func mapTest(n *Node, arg string, present bool) func(Value) bool {
	if len(n.Member) == 1 {
		if present {
			return func(v Value) bool { return len(v.entries) > 0 }
		}

		return func(v Value) bool { return hasKey(v.entries, arg) }
	}

	key := memberKey(n)

	if present {
		return func(v Value) bool { return hasKey(v.entries, key) }
	}

	value := textTest(n)

	return func(v Value) bool { return anyEntry(v.entries, key, value) }
}

// memberKey is the map key a member path names: all of it after the field.
func memberKey(n *Node) string {
	parts := make([]string, 0, len(n.Member)-1)

	for _, word := range n.Member[1:] {
		parts = append(parts, strings.ToLower(word.Text))
	}

	return strings.Join(parts, ".")
}

// anyEntry tests every value whose key is key in any case.
func anyEntry(entries map[string]string, key string, test func(string) bool) bool {
	for k, v := range entries {
		if strings.ToLower(k) == key && test(v) {
			return true
		}
	}

	return false
}

func hasKey(entries map[string]string, key string) bool {
	return anyEntry(entries, key, func(string) bool { return true })
}

// textTest compares text to the restriction's value, reading a "*" at either
// end as a wildcard. A has test looks for a value without one anywhere, and
// takes a quoted "*" literally; an equality test does not, as in AIP-160.
func textTest(n *Node) func(string) bool {
	want := strings.ToLower(n.Arg.Text)
	compare := func(s string) bool { return s == want }

	if n.Op == OpHas {
		compare = func(s string) bool { return strings.Contains(s, want) }
	}

	if n.Op != OpHas || !n.Arg.Quoted {
		rest, open := strings.CutPrefix(want, "*")
		rest, openEnd := strings.CutSuffix(rest, "*")

		switch {
		case open && openEnd, want == "*":
			compare = func(s string) bool { return strings.Contains(s, rest) }
		case open:
			compare = func(s string) bool { return strings.HasSuffix(s, rest) }
		case openEnd:
			compare = func(s string) bool { return strings.HasPrefix(s, rest) }
		}
	}

	return func(s string) bool { return compare(strings.ToLower(s)) }
}

func ordered(op Op, order int) bool {
	switch op {
	case OpLt:
		return order < 0
	case OpLe:
		return order <= 0
	case OpGt:
		return order > 0
	case OpGe:
		return order >= 0
	default:
		return order == 0
	}
}

func parseTime(s string) (time.Time, error) {
	if day, err := time.Parse(time.DateOnly, s); err == nil {
		return day, nil
	}

	return time.Parse(time.RFC3339, strings.ToUpper(s))
}

func wordError(kind ErrorKind, word Word, message string) error {
	return &Error{Kind: kind, Offset: word.Pos, Length: word.End - word.Pos, Message: message}
}

func memberError(kind ErrorKind, path []Word, message string) error {
	start, end := path[0].Pos, path[len(path)-1].End

	return &Error{Kind: kind, Offset: start, Length: end - start, Message: message}
}

func pathText(path []Word) string {
	var b strings.Builder

	writePath(&b, path)

	return b.String()
}

func functionError(call *Node) error {
	name := pathText(call.Member)
	message := fmt.Sprintf("no function %q; quote the text to search for it", name)

	if isKeyword(token{kind: tokText, text: name}) {
		message = fmt.Sprintf("%s( calls a function; put a space after %[1]s", name)
	}

	return memberError(ErrFunction, call.Member, message)
}

var operatorSigns = map[Op]string{
	OpHas: ":", OpEq: "=", OpNe: "!=", OpLt: "<", OpLe: "<=", OpGt: ">", OpGe: ">=",
}

func (f Field[T]) operatorError(n *Node) error {
	message := fmt.Sprintf("%q is a %s field and takes no %q",
		pathText(n.Member), kindNames[f.Kind], operatorSigns[n.Op])

	if f.Kind == Map && len(n.Member) == 1 {
		message += fmt.Sprintf("; compare one entry with %s.<key>", f.Name)
	}

	return memberError(ErrOperator, n.Member, message)
}

func (s Set[T]) unknownField(n *Node) error {
	name := pathText(n.Member)
	message := fmt.Sprintf("no field %q here", name)

	if near := s.nearest(n.Member[0].Text); near != "" && len(n.Member) == 1 {
		message += fmt.Sprintf("; did you mean %q?", near)
	} else if n.Op == OpHas && n.Arg.Text != "" {
		message += fmt.Sprintf("; to search for the text, quote it: %q", name+":"+n.Arg.Text)
	}

	return memberError(ErrUnknownField, n.Member, message)
}

// nearest is the field at most two edits from name, and fewer than name is
// long, or a short name would be near everything.
func (s Set[T]) nearest(name string) string {
	runes := []rune(strings.ToLower(name))
	best, distance := "", min(3, len(runes))

	for _, field := range s.Info() {
		if d := editDistance(runes, []rune(field.Name)); d < distance {
			best, distance = field.Name, d
		}
	}

	return best
}

// editDistance counts a swap of two neighbours as one edit, being the commonest
// slip of the fingers.
func editDistance(a, b []rune) int {
	var before []int

	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}

	for i := range a {
		next := make([]int, len(b)+1)
		next[0] = i + 1

		for j := range b {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}

			next[j+1] = min(row[j]+cost, row[j+1]+1, next[j]+1)

			if i > 0 && j > 0 && a[i] == b[j-1] && a[i-1] == b[j] {
				next[j+1] = min(next[j+1], before[j-1]+1)
			}
		}

		before, row = row, next
	}

	return row[len(b)]
}
