package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/radiergummi/cetacean/internal/api/linkset"

	"github.com/radiergummi/cetacean/internal/spec"
)

// catalogDocument is the wire shape, declared separately from linkset.Document
// so parsing does not go through the code that wrote it.
type catalogDocument struct {
	Linkset []map[string]json.RawMessage `json:"linkset"`
}

type catalogTarget struct {
	Href  string `json:"href"`
	Type  string `json:"type"`
	Title string `json:"title"`
}

// contexts keys each link context by its anchor.
func (d catalogDocument) contexts(t *testing.T) map[string]map[string][]catalogTarget {
	t.Helper()

	out := make(map[string]map[string][]catalogTarget, len(d.Linkset))

	for _, raw := range d.Linkset {
		anchorRaw, ok := raw["anchor"]
		if !ok {
			t.Fatalf("link context carries no anchor: %v", raw)
		}

		var anchor string
		if err := json.Unmarshal(anchorRaw, &anchor); err != nil {
			t.Fatalf("anchor is not a string: %v", err)
		}

		relations := make(map[string][]catalogTarget)

		for name, value := range raw {
			if name == "anchor" {
				continue
			}

			var targets []catalogTarget
			if err := json.Unmarshal(value, &targets); err != nil {
				t.Fatalf("relation %q is not a list of targets: %v", name, err)
			}

			relations[name] = targets
		}

		out[anchor] = relations
	}

	return out
}

// targets returns every link target, in a stable order.
func (d catalogDocument) targets(t *testing.T) []catalogTarget {
	t.Helper()

	var found []catalogTarget

	for _, relations := range d.contexts(t) {
		for _, targets := range relations {
			found = append(found, targets...)
		}
	}

	sort.Slice(found, func(i, j int) bool {
		if found[i].Href != found[j].Href {
			return found[i].Href < found[j].Href
		}

		return found[i].Type < found[j].Type
	})

	return found
}

// fetchCatalog drives the catalog route and parses the response. An empty
// accept sends no Accept header.
func fetchCatalog(
	t *testing.T,
	router http.Handler,
	requestPath, accept string,
) catalogDocument {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, requestPath, nil)
	req.Host = "cetacean.example.com"

	if accept != "" {
		req.Header.Set("Accept", accept)
	}

	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	// RFC 9727 §4.2 permits no other format.
	if got := rec.Header().Get("Content-Type"); got != linkset.MediaType {
		t.Errorf("Content-Type = %q, want %q", got, linkset.MediaType)
	}

	var doc catalogDocument
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("parse catalog: %v\nbody: %s", err, rec.Body.String())
	}

	return doc
}

// Keeps the catalog honest: every target is driven against the router that
// published it and must answer with the media type claimed. The assertion is the
// media type rather than "not 404", since the SPA fallback answers every
// unrouted path with 200 and HTML.
func TestAPICatalogTargetsAnswerAsAdvertised(t *testing.T) {
	spec.Satisfies(t,
		"http/rfc9727/catalog-at-the-well-known-path",
		"http/rfc9727/get-returns-a-catalog-document",
		"http/rfc9727/catalog-is-linkset-json",
		"http/rfc9727/linkset-carries-a-profile-parameter",
	)

	router := newSeededTestRouter(t)

	// Spelled out rather than taken from apiCatalogPath: RFC 9727 §2 fixes the
	// name, so a test that followed the constant would follow it anywhere.
	doc := fetchCatalog(t, router, "/.well-known/api-catalog", "")

	targets := doc.targets(t)
	if len(targets) == 0 {
		t.Fatal("the catalog names no targets at all")
	}

	var typed int

	var documented bool

	for _, target := range targets {
		// The documentation site is not this router's to answer for.
		if strings.HasPrefix(target.Href, documentationSite+"/") {
			documented = true

			continue
		}

		if target.Type != "" {
			typed++
		}

		t.Run(target.Href+" "+target.Type, func(t *testing.T) {
			parsed, err := url.Parse(target.Href)
			if err != nil {
				t.Fatalf("not a URL: %v", err)
			}

			if !parsed.IsAbs() {
				t.Fatal("href is relative; a linkset target must be a URI")
			}

			accept := target.Type
			if accept == "" {
				accept = "*/*"
			}

			req := httptest.NewRequest(http.MethodGet, parsed.Path, nil)
			req.Header.Set("Accept", accept)
			rec := httptest.NewRecorder()

			router.ServeHTTP(rec, req)

			if rec.Code == http.StatusNotFound {
				t.Fatalf(
					"the catalog publishes this URI but the router answers 404: %s",
					strings.TrimSpace(rec.Body.String()),
				)
			}

			if target.Type == "" {
				return
			}

			// The response may carry parameters the catalog does not state.
			got, _, _ := strings.Cut(rec.Header().Get("Content-Type"), ";")
			if strings.TrimSpace(got) != target.Type {
				t.Errorf(
					"the catalog advertises %q but the endpoint answered %q (status %d) "+
						"— either the catalog is stale, or the route moved and the SPA "+
						"fallback is answering in its place",
					target.Type, got, rec.Code,
				)
			}
		})
	}

	// Without a floor, a catalog that stopped declaring types walks clean
	// while asserting nothing.
	if typed < 4 {
		t.Errorf("only %d targets declared a media type; the walk checks little", typed)
	}

	if !documented {
		t.Error("the catalog does not name the documentation site")
	}
}

// TestAPICatalogCarriesItemLinks pins RFC 9727 §3.1's only MUST: item names a
// member API. A catalog of service-desc and describedby links alone is a
// sitemap of one API, which is not what this URI means.
func TestAPICatalogCarriesItemLinks(t *testing.T) {
	spec.Satisfies(t,
		"http/rfc9727/catalog-links-to-api-endpoints",
	)

	router := newSeededTestRouter(t)

	doc := fetchCatalog(t, router, apiCatalogPath, "")
	contexts := doc.contexts(t)

	catalogAnchor := "http://cetacean.example.com" + apiCatalogPath

	relations, ok := contexts[catalogAnchor]
	if !ok {
		t.Fatalf("no context anchored at the catalog itself (%s); have %v",
			catalogAnchor, contexts)
	}

	items := relations["item"]
	if len(items) == 0 {
		t.Fatal("the catalog carries no item links — RFC 9727 §3.1's only MUST")
	}

	for _, item := range items {
		if item.Href == "" {
			t.Error("an item link carries no href")
		}

		if item.Title == "" {
			t.Errorf("the item %q carries no title", item.Href)
		}
	}
}

// TestAPICatalogOmitsUnmountedAPIs holds the catalog to what the process
// serves: with auth.mode "none" there is no MCP metadata document to advertise.
// Documents are asserted by full URL: one is the other's prefix, so a substring
// check cannot tell which endpoint a client would be sent to.
func TestAPICatalogOmitsUnmountedAPIs(t *testing.T) {
	const (
		apiMeta = `"http://cetacean.example.com/.well-known/oauth-protected-resource"`
		mcpMeta = `"http://cetacean.example.com/.well-known/oauth-protected-resource/mcp"`
	)

	tests := []struct {
		name        string
		mounts      catalogMounts
		wantMCPItem bool
		wantAPIMeta bool
		wantMCPMeta bool
	}{
		{
			name:   "neither mounted",
			mounts: catalogMounts{},
		},
		{
			name:        "MCP without an authorization server",
			mounts:      catalogMounts{mcp: true},
			wantMCPItem: true,
		},
		{
			name:        "MCP with an authorization server, API tokens off",
			mounts:      catalogMounts{mcp: true, oauthMetadata: true},
			wantMCPItem: true,
			wantMCPMeta: true,
		},
		{
			name:        "both resources offered",
			mounts:      catalogMounts{mcp: true, oauthMetadata: true, apiTokens: true},
			wantMCPItem: true,
			wantAPIMeta: true,
			wantMCPMeta: true,
		},
		{
			name:        "the API alone is a resource",
			mounts:      catalogMounts{oauthMetadata: true, apiTokens: true},
			wantAPIMeta: true,
		},
		{
			// The document only exists because the authorization server mounted
			// it, so naming it without one would advertise a 404. main.go cannot
			// currently produce this combination; the guard is what keeps that
			// true of the catalog rather than of the wiring.
			name:   "API tokens without an authorization server names nothing",
			mounts: catalogMounts{mcp: true, apiTokens: true},

			wantMCPItem: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, apiCatalogPath, nil)
			req.Host = "cetacean.example.com"
			rec := httptest.NewRecorder()

			HandleAPICatalog(tt.mounts)(rec, req)

			body := rec.Body.String()

			names := strings.Contains(body, `"http://cetacean.example.com/mcp"`)
			if names != tt.wantMCPItem {
				t.Errorf("names /mcp = %v, want %v; body: %s", names, tt.wantMCPItem, body)
			}

			if got := strings.Contains(body, `"`+documentationSite+`/mcp"`); got != tt.wantMCPItem {
				t.Errorf("names the MCP documentation = %v, want %v; body: %s",
					got, tt.wantMCPItem, body)
			}

			if got := strings.Contains(body, apiMeta); got != tt.wantAPIMeta {
				t.Errorf("names the API's metadata = %v, want %v; body: %s",
					got, tt.wantAPIMeta, body)
			}

			if got := strings.Contains(body, mcpMeta); got != tt.wantMCPMeta {
				t.Errorf("names /mcp's metadata = %v, want %v; body: %s",
					got, tt.wantMCPMeta, body)
			}
		})
	}
}

// TestAPICatalogIsAbsoluteUnderABasePath: under CETACEAN_BASE_PATH every URI
// must carry the prefix, or it addresses a path the deployment does not
// serve.
func TestAPICatalogIsAbsoluteUnderABasePath(t *testing.T) {
	spec.Satisfies(t,
		"http/rfc9264/an-anchor-is-not-a-relative-reference",
		"http/rfc9264/an-href-is-not-a-relative-reference",
	)

	router := newBasePathTestRouter(t, "/cetacean")

	doc := fetchCatalog(t, router, "/cetacean"+apiCatalogPath, "")

	targets := doc.targets(t)
	if len(targets) == 0 {
		t.Fatal("the catalog names no targets at all")
	}

	for _, target := range targets {
		if strings.HasPrefix(target.Href, documentationSite+"/") {
			continue
		}

		if !strings.HasPrefix(target.Href, "http://cetacean.example.com/cetacean") {
			t.Errorf("href %q does not carry the base path", target.Href)
		}
	}

	for anchor := range doc.contexts(t) {
		if !strings.HasPrefix(anchor, "http://cetacean.example.com/cetacean") {
			t.Errorf("anchor %q is a relative reference", anchor)
		}
	}
}

// TestAPICatalogETagIsStable fails if relations serialize in map order: Go
// randomizes it, so no conditional GET would ever match.
func TestAPICatalogETagIsStable(t *testing.T) {
	router := newSeededTestRouter(t)

	var first string

	for i := range 8 {
		req := httptest.NewRequest(http.MethodGet, apiCatalogPath, nil)
		req.Host = "cetacean.example.com"
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatal("no ETag on the catalog")
		}

		if i == 0 {
			first = etag

			continue
		}

		if etag != first {
			t.Fatalf("ETag changed between identical requests: %q then %q", first, etag)
		}
	}
}

// RFC 9727 §2: a HEAD to the catalog answers with the api-catalog link relation,
// so a client can confirm what it found without pulling the document.
func TestAPICatalogAnswersHEADWithTheLinkRelation(t *testing.T) {
	spec.Satisfies(t, "http/rfc9727/head-returns-the-link-relation")

	router := newSeededTestRouter(t)

	req := httptest.NewRequest(http.MethodHead, apiCatalogPath, nil)
	req.Host = "cetacean.example.com"

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	var named bool

	for _, link := range rec.Header().Values("Link") {
		if strings.Contains(link, `rel="api-catalog"`) {
			named = true
		}
	}

	if !named {
		t.Errorf("HEAD names no api-catalog relation: %v", rec.Header().Values("Link"))
	}
}

// RFC 9264 §4 would rather have title* than title, so a reader outside the
// HTTP exchange can tell what language a label is in. This pins the choice:
// the catalog writes title, with an untagged English string.
func TestAPICatalogTitlesAreUntagged(t *testing.T) {
	spec.Satisfies(t, "http/rfc9264/title-star-is-preferred")

	router := newSeededTestRouter(t)
	doc := fetchCatalog(t, router, apiCatalogPath, "")

	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(body), `"title*"`) {
		t.Error("the catalog emits title*; the deferral is stale")
	}

	var titled bool
	for _, target := range doc.targets(t) {
		if target.Title != "" {
			titled = true
		}
	}
	if !titled {
		t.Error("no target carries a title at all, so nothing is deferred")
	}
}
