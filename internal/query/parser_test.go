package query

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

type parseCase struct {
	Name        string `json:"name"`
	Query       string `json:"query"`
	Tree        string `json:"tree"`
	ErrorOffset *int   `json:"errorOffset"`
	ErrorKind   string `json:"errorKind"` // "limit", or a syntax error when absent
}

func loadCases(tb testing.TB) []parseCase {
	tb.Helper()

	raw, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		tb.Fatal(err)
	}

	var cases []parseCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		tb.Fatal(err)
	}

	return cases
}

func TestParseCases(t *testing.T) {
	for _, tt := range loadCases(t) {
		t.Run(tt.Name, func(t *testing.T) {
			node, err := Parse(tt.Query)

			if tt.ErrorOffset == nil {
				if err != nil {
					t.Fatalf("Parse(%q): %v", tt.Query, err)
				}

				if got := node.String(); got != tt.Tree {
					t.Errorf("Parse(%q)\n got %s\nwant %s", tt.Query, got, tt.Tree)
				}

				return
			}

			kind := ErrSyntax
			if tt.ErrorKind == "limit" {
				kind = ErrLimit
			}

			failure := wantError(t, err, kind)
			if failure.Offset != *tt.ErrorOffset {
				t.Errorf("Parse(%q) failed at %d (%s), want %d",
					tt.Query, failure.Offset, failure.Message, *tt.ErrorOffset)
			}
		})
	}
}

func wantError(t *testing.T, err error, kind ErrorKind) *Error {
	t.Helper()

	var failure *Error
	if !errors.As(err, &failure) {
		t.Fatalf("err = %v, want a *Error", err)
	}

	if failure.Kind != kind {
		t.Fatalf("kind = %d (%s), want %d", failure.Kind, failure.Message, kind)
	}

	return failure
}

func TestParseMessages(t *testing.T) {
	for input, want := range map[string]string{
		"name:OR":          `quote "OR" to use it as a value`,
		"image:nginx:1.25": `"nginx:1.25"`,
		"NOT(a OR b)":      "a space after NOT",
	} {
		_, err := Parse(input)
		if failure := wantError(t, err, ErrSyntax); !strings.Contains(failure.Message, want) {
			t.Errorf("Parse(%q) says %q, want it to hold %q", input, failure.Message, want)
		}
	}
}

func TestParsePositions(t *testing.T) {
	node, err := Parse(`ü -label.a:"b c"`)
	if err != nil {
		t.Fatal(err)
	}

	not := node.Children[1]
	has := not.Children[0]

	if not.Pos != 2 || not.End != 16 || has.Pos != 3 || has.End != 16 {
		t.Errorf("not spans %d-%d, has %d-%d", not.Pos, not.End, has.Pos, has.End)
	}

	if key := has.Member[1]; key.Pos != 9 || key.End != 10 {
		t.Errorf("key spans %d-%d, want 9-10", key.Pos, key.End)
	}

	if has.Arg.Pos != 11 || has.Arg.End != 16 {
		t.Errorf("arg spans %d-%d, want 11-16", has.Arg.Pos, has.Arg.End)
	}
}

func TestParseLimits(t *testing.T) {
	nested := func(depth int) string {
		return strings.Repeat("(", depth) + "a" + strings.Repeat(")", depth)
	}

	for name, input := range map[string]string{
		"length":     strings.Repeat("a", 1001),
		"conditions": strings.Repeat("a ", 51),
		"depth":      nested(11),
		"call depth": strings.Repeat("f(", 11) + "a" + strings.Repeat(")", 11),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(input)
			_ = wantError(t, err, ErrLimit)
		})
	}

	for name, input := range map[string]string{
		"length, in characters": strings.Repeat("ü", 1000),
		"conditions":            strings.Repeat("a ", 50),
		"depth":                 nested(10),
		"depth, side by side":   strings.Repeat("(a) ", 11),
	} {
		t.Run("within "+name, func(t *testing.T) {
			if _, err := Parse(input); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestParseEmpty(t *testing.T) {
	for _, input := range []string{"", "   ", "\t\n"} {
		if node, err := Parse(input); node != nil || err != nil {
			t.Errorf("Parse(%q) = %v, %v; want nil, nil", input, node, err)
		}
	}
}
