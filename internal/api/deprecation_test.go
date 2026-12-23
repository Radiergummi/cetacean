package api

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/radiergummi/cetacean/internal/spec"
)

func deprecationLinks(w *httptest.ResponseRecorder) []string {
	var links []string

	for _, link := range w.Header().Values("Link") {
		if strings.Contains(link, `rel="deprecation"`) {
			links = append(links, link)
		}
	}

	return links
}

func TestDeprecationHeaderIsADate(t *testing.T) {
	spec.Satisfies(t, "http/rfc9745/value-is-a-date")

	router := newTestRouterWithCache(t, queryCache())

	for _, params := range [][]string{
		{"filter", `state == "failed"`},
		{"search", "web"},
		{"query", "web", "search", "web"},
	} {
		w := getQuery(t, router, "/services", params...)

		got := w.Header().Values("Deprecation")
		if len(got) != 1 || !regexp.MustCompile(`^@[0-9]+$`).MatchString(got[0]) {
			t.Errorf("%v: Deprecation = %q, want one date item", params, got)
		}
	}
}

func TestDeprecationLinksToItsDocumentation(t *testing.T) {
	spec.Satisfies(t, "http/rfc9745/documentation-guides-the-migration")

	router := newTestRouterWithCache(t, queryCache())
	w := getQuery(t, router, "/services", "search", "b", "filter", `name != ""`, "limit", "1")

	links := deprecationLinks(w)
	if len(links) != 1 || !strings.Contains(links[0], "/api#deprecated-parameters>") {
		t.Errorf("deprecation links = %q, want the one section of the docs", links)
	}

	all := strings.Join(w.Header().Values("Link"), "\n")
	for _, relation := range []string{`rel="next"`, `rel="alternate"`} {
		if !strings.Contains(all, relation) {
			t.Errorf("no %s beside the deprecation link:\n%s", relation, all)
		}
	}
}

func TestDeprecationHasNoSunset(t *testing.T) {
	spec.Satisfies(t, "http/rfc9745/sunset-is-not-earlier", "http/rfc8594/sunset-is-in-the-future")

	w := getQuery(t, newTestRouterWithCache(t, queryCache()), "/services", "search", "web")
	if w.Header().Get("Deprecation") == "" {
		t.Fatal("not deprecated, so a Sunset would say nothing")
	}

	if got := w.Header().Get("Sunset"); got != "" {
		t.Errorf("Sunset = %q, with no removal date set", got)
	}
}

func TestDeprecationIsForTheOldParametersOnly(t *testing.T) {
	router := newTestRouterWithCache(t, queryCache())

	for _, params := range [][]string{nil, {"query", "web"}, {"sort", "name"}} {
		w := getQuery(t, router, "/services", params...)

		if got := w.Header().Get("Deprecation"); got != "" || len(deprecationLinks(w)) > 0 {
			t.Errorf("%v: Deprecation = %q, links %q", params, got, deprecationLinks(w))
		}
	}
}

func TestDeprecationOnEveryListAndA304(t *testing.T) {
	router := newTestRouterWithCache(t, queryCache())

	for _, path := range []string{
		"/nodes", "/services", "/tasks", "/stacks", "/configs",
		"/secrets", "/networks", "/volumes", "/ports", "/services.csv",
	} {
		w := getQuery(t, router, path, "filter", "true")
		if w.Code != http.StatusOK || w.Header().Get("Deprecation") == "" {
			t.Errorf("%s: status %d, Deprecation %q", path, w.Code, w.Header().Get("Deprecation"))
		}

		r := httptest.NewRequestWithContext(
			t.Context(), http.MethodGet, path+"?filter=true", nil,
		)
		r.Header.Set("Accept", "application/json")
		r.Header.Set("If-None-Match", w.Header().Get("ETag"))

		again := httptest.NewRecorder()
		router.ServeHTTP(again, r)

		if again.Code != http.StatusNotModified || again.Header().Get("Deprecation") == "" {
			t.Errorf("%s: conditional status %d, Deprecation %q",
				path, again.Code, again.Header().Get("Deprecation"))
		}
	}
}
