package query

import (
	"slices"
	"strings"
	"time"
)

// Kind is a field's type, which decides what each operator means on it.
type Kind uint8

const (
	Text    Kind = iota
	Keyword      // Field.Values is the set
	Number
	Time
	Bool
	List
	Map
	Ref // matches a name or a full ID
)

var kindNames = [...]string{
	Text: "text", Keyword: "keyword", Number: "number", Time: "time",
	Bool: "boolean", List: "list", Map: "map", Ref: "reference",
}

// Value is what one item holds for a field.
type Value struct {
	unknown bool
	flag    bool
	number  int64
	text    string // Text, Keyword, and a Ref's name
	id      string // Ref only
	time    time.Time
	items   []string
	entries map[string]string
}

func TextValue(s string) Value           { return Value{text: s} }
func NumberValue(n int64) Value          { return Value{number: n} }
func TimeValue(t time.Time) Value        { return Value{time: t} }
func BoolValue(b bool) Value             { return Value{flag: b} }
func ListValue(items []string) Value     { return Value{items: items} }
func MapValue(m map[string]string) Value { return Value{entries: m} }

// RefValue refers to another resource. An empty name matches by ID only.
func RefValue(name, id string) Value { return Value{text: name, id: id} }

// Unknown says the item has no such thing; see Predicate.Match.
func Unknown() Value { return Value{unknown: true} }

// Field is one name a query may use. Get's value must be of the field's Kind.
type Field[T any] struct {
	Name        string
	Kind        Kind
	Values      []string // Keyword only
	Description string   // one line, shown by GET /api/filters
	Get         func(T) Value
}

// Set is the fields one collection can be queried by.
type Set[T any] struct {
	freeText func(item T, word string) bool
	fields   map[string]Field[T]
}

// NewSet builds a Set. freeText reports whether item matches one bare word,
// already lower-cased; without it a query may hold no bare word.
func NewSet[T any](freeText func(item T, word string) bool, fields ...Field[T]) Set[T] {
	set := Set[T]{freeText: freeText, fields: make(map[string]Field[T], len(fields))}

	for _, field := range fields {
		set.fields[field.Name] = field
	}

	return set
}

// FieldInfo describes a field to a client.
type FieldInfo struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"` // text, keyword, number, time, boolean, list, map, reference
	Values      []string `json:"values,omitempty"`
	Description string   `json:"description"`
}

// Info describes every field, sorted by name.
func (s Set[T]) Info() []FieldInfo {
	info := make([]FieldInfo, 0, len(s.fields))

	for _, field := range s.fields {
		info = append(info, FieldInfo{
			Name:        field.Name,
			Type:        kindNames[field.Kind],
			Values:      field.Values,
			Description: field.Description,
		})
	}

	slices.SortFunc(info, func(a, b FieldInfo) int { return strings.Compare(a.Name, b.Name) })

	return info
}
