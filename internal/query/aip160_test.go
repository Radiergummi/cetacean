package query

import (
	"strings"
	"testing"
	"time"

	"github.com/radiergummi/cetacean/internal/spec"
)

func refused(t *testing.T, kind ErrorKind, inputs ...string) {
	t.Helper()

	for _, input := range inputs {
		_, err := Compile(input, testFields())
		_ = wantError(t, err, kind)
	}
}

func TestAIP160Literals(t *testing.T) {
	spec.Satisfies(t, "aip/aip-160/literals-may-consider-certain-fields")

	check(t, "failed", item{name: "failed"}, item{state: "failed"})
}

func TestAIP160LogicalOperators(t *testing.T) {
	web, api := item{name: "web", state: "failed"}, item{name: "api", state: "running"}

	t.Run("AND and OR", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/and-and-or")

		check(t, "name:web AND state:failed", web, item{name: "web", state: "running"})
		check(t, "name:web OR name:api OR name:db", api, item{name: "cache"})
	})

	t.Run("OR binds tighter, without parentheses", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/parentheses-are-not-required")

		check(t, "state:failed AND name:web OR name:api", web, api)
	})

	t.Run("negation", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/unary-negation")

		check(t, "NOT name:web", api, web)
	})

	t.Run("both negations", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/both-negations")

		check(t, "NOT name:web", api, web)
		check(t, "-name:web", api, web)
	})
}

func TestAIP160ComparisonOperators(t *testing.T) {
	t.Run("ordering is for numbers and times", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/comparison-operators")

		check(t, "code >= 42", item{code: 42}, item{code: 41})
		check(t, "at < 2026-11-01", item{}, item{at: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)})
		refused(t, ErrOperator, `name > "foo"`, `name <= "foo"`, "state < failed", "ok > false")
		check(t, "ok = true", item{ok: true}, item{})
	})

	t.Run("enum case", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/enums-are-case-sensitive")

		check(t, "state = FAILED", item{state: "failed"}, item{state: "running"})
	})

	t.Run("booleans", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/booleans-are-true-and-false")

		check(t, "ok = true", item{ok: true}, item{})
		check(t, "ok = false", item{}, item{ok: true})
		refused(t, ErrValue, "ok = 1", "ok = null")
	})

	t.Run("numbers", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/numbers-may-be-floats")

		check(t, "code = 42", item{code: 42}, item{})
		refused(t, ErrValue, "code = 1.5", "code = 2.997e9")
	})

	t.Run("durations", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/durations")

		refused(t, ErrValue, "code > 20s", "at > 1.2s")
	})

	t.Run("timestamps", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/timestamps")

		at := time.Date(2012, 4, 21, 15, 30, 0, 0, time.UTC)
		check(t, `at = "2012-04-21T11:30:00-04:00"`, item{at: at}, item{at: at.Add(time.Second)})
	})

	t.Run("wildcards", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/wildcards")

		check(t, `name = "*.foo"`, item{name: "a.foo"}, item{name: "a.foo.b"})
		check(t, `name = "foo.*"`, item{name: "foo.a"}, item{name: "b.foo.a"})
	})

	t.Run("the field is on the left", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/field-names-on-the-left")

		refused(t, ErrUnknownField, "42 = code", "true = ok")
	})
}

func TestAIP160Traversal(t *testing.T) {
	labeled := item{labels: map[string]string{"tier": "front"}}

	t.Run("a dot reaches a map's keys only", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/traversal")

		check(t, "label.tier = front", labeled, item{})
		refused(t, ErrUnknownField, "name.first = a")
	})

	t.Run("an undefined field", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/undefined-fields-are-refused")

		refused(t, ErrUnknownField, "nothing.at.all = 1", "state.x:failed")
	})

	t.Run("an undefined key", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/undefined-map-keys")

		if matches(t, "label.zone = front", labeled) {
			t.Error("a key the item lacks matches")
		}
	})

	t.Run("an unset key is skipped, even by !=", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/unset-traversal-is-skipped")

		check(t, "label.tier != back", labeled, item{})
		check(t, "label.tier != back", labeled, item{labels: map[string]string{"zone": "a"}})
	})

	t.Run("not through a list", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/no-traversal-through-a-list")

		refused(t, ErrUnknownField, "tag.0 = deploy", "e[0].foo = 42")
	})
}

func TestAIP160Has(t *testing.T) {
	spec.Satisfies(t, "aip/aip-160/has-operator")

	tagged := item{tags: []string{"42"}, labels: map[string]string{"foo": "42"}}

	for _, input := range []string{
		"tag:42", "tag:*", "label:foo", "label.foo:*", "label.foo:42", "label:*",
	} {
		check(t, input, tagged, item{})
	}
}

func TestAIP160Functions(t *testing.T) {
	spec.Satisfies(t, "aip/aip-160/functions")

	refused(t, ErrFunction, "now()", `regex(name, "x")`, "at > now()")
}

func TestAIP160Limitations(t *testing.T) {
	spec.Satisfies(t, "aip/aip-160/limitations")

	refused(t, ErrLimit,
		strings.Repeat("a", MaxLength+1),
		strings.Repeat("a ", MaxConditions+1),
		strings.Repeat("(", MaxDepth+1)+"a"+strings.Repeat(")", MaxDepth+1),
	)
}

func TestAIP160Validation(t *testing.T) {
	t.Run("a non-compliant filter", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/invalid-filters-are-refused")

		refused(t, ErrSyntax, "name = ", "(web", "a AND")
	})

	t.Run("fields exist", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/fields-must-exist")

		refused(t, ErrUnknownField, "age = 3")
	})

	t.Run("values align", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/values-must-align-to-the-type")

		refused(t, ErrValue, "code=hello")
	})

	t.Run("bounded values", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/bounded-values-must-be-in-the-set")

		refused(t, ErrValue, "state = bogus", "state:bogus")
	})

	t.Run("standardized values", func(t *testing.T) {
		spec.Satisfies(t, "aip/aip-160/standardized-values-must-conform")

		refused(t, ErrValue, "at > yesterday", `at > "2026-11-01 10:00"`)
	})
}
