package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/radiergummi/cetacean/internal/api/problem"
	"github.com/radiergummi/cetacean/internal/query"
)

// errRepeatedQuery refuses a second query: reading one of the two would drop
// conditions without a word.
var errRepeatedQuery = errors.New("query given more than once")

// errMalformedQuery refuses a query net/url drops, which would list everything.
var errMalformedQuery = errors.New(
	`query is not valid in a URL; percent-encode it, ";" as %3B and "%" as %25`,
)

// listQuery reads the query parameter. One that is all whitespace is no query.
func listQuery(r *http.Request) (string, error) {
	for pair := range strings.SplitSeq(r.URL.RawQuery, "&") {
		raw, _, _ := strings.Cut(pair, "=")
		if name, err := url.QueryUnescape(raw); err != nil || name != "query" {
			continue
		}

		if _, err := url.ParseQuery(pair); err != nil {
			return "", errMalformedQuery
		}
	}

	values := r.URL.Query()["query"]

	switch len(values) {
	case 0:
		return "", nil
	case 1:
		if strings.TrimSpace(values[0]) == "" {
			return "", nil
		}

		return values[0], nil
	default:
		return "", errRepeatedQuery
	}
}

// writeQueryError writes the refusal of a query, saying where in it the
// problem is when the language found it.
func writeQueryError(w http.ResponseWriter, r *http.Request, err error) {
	code := "FLT002"
	detail := problem.Detail{Detail: err.Error(), Parameter: "query"}

	if refused, ok := errors.AsType[*query.Error](err); ok {
		detail.Offset, detail.Length = &refused.Offset, refused.Length

		if refused.Kind == query.ErrLimit {
			code = "FLT001"
		}
	}

	problem.WriteDetail(w, r, code, detail)
}

// queryCheckInterval is how many items are matched between looks at the clock.
const queryCheckInterval = 1024

// queryFilter keeps the items input matches, in place for the reason exprFilter
// gives. It reports false once it has written a problem.
func queryFilter[T any](
	items []T,
	input string,
	set query.Set[T],
	w http.ResponseWriter,
	r *http.Request,
) ([]T, bool) {
	if input == "" {
		return items, true
	}

	predicate, err := query.Compile(input, set)
	if err != nil {
		writeQueryError(w, r, err)

		return nil, false
	}

	ctx, cancel := context.WithTimeout(r.Context(), filterBudget)
	defer cancel()

	filtered := items[:0]

	for i, item := range items {
		if i%queryCheckInterval == 0 && ctx.Err() != nil {
			problem.WriteDetail(w, r, "FLT004", problem.Detail{
				Detail: "query too expensive to evaluate over this list", Parameter: "query",
			})

			return nil, false
		}

		if predicate.Match(item) {
			filtered = append(filtered, item)
		}
	}

	return filtered, true
}
