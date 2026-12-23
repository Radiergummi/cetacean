package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/radiergummi/cetacean/internal/cache"

	"github.com/radiergummi/cetacean/internal/spec"
)

func TestCORS_Disabled(t *testing.T) {
	handler := cors(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	r := httptest.NewRequest("GET", "/nodes", nil)
	r.Header.Set("Origin", "https://example.com")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("expected no ACAO header when disabled, got %q", got)
	}
}

func TestCORS_AllowedOrigin(t *testing.T) {
	spec.Satisfies(t, "oauth/rfc9700/cors-may-be-supported-at-the-other-endpoints")

	cfg := &CORSConfig{AllowedOrigins: []string{"https://example.com"}}
	handler := cors(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	r := httptest.NewRequest("GET", "/nodes", nil)
	r.Header.Set("Origin", "https://example.com")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://example.com" {
		t.Errorf("ACAO = %q, want %q", got, "https://example.com")
	}
	if got := w.Header().Get("Access-Control-Expose-Headers"); got == "" {
		t.Error("expected Expose-Headers to be set")
	}
	if got := w.Header().Get("Vary"); got != "Origin" {
		t.Errorf("Vary = %q, want %q", got, "Origin")
	}
}

func TestCORSMatchesAnOriginWhateverItsCaseOrDefaultPort(t *testing.T) {
	cfg := &CORSConfig{AllowedOrigins: []string{"https://example.com"}}
	handler := cors(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	for _, origin := range []string{"https://EXAMPLE.com", "https://example.com:443"} {
		r := httptest.NewRequest("GET", "/nodes", nil)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)

		if got := w.Header().Get("Access-Control-Allow-Origin"); got != origin {
			t.Errorf("%s: ACAO = %q, want it reflected", origin, got)
		}
	}
}

func TestCORS_DisallowedOrigin(t *testing.T) {
	cfg := &CORSConfig{AllowedOrigins: []string{"https://example.com"}}
	handler := cors(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	r := httptest.NewRequest("GET", "/nodes", nil)
	r.Header.Set("Origin", "https://evil.com")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("expected no ACAO for disallowed origin, got %q", got)
	}
}

func TestCORS_Wildcard(t *testing.T) {
	cfg := &CORSConfig{AllowedOrigins: []string{"*"}}
	handler := cors(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	r := httptest.NewRequest("GET", "/nodes", nil)
	r.Header.Set("Origin", "https://anything.example.com")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://anything.example.com" {
		t.Errorf("ACAO = %q, want reflected origin", got)
	}
}

func TestCORS_Preflight(t *testing.T) {
	cfg := &CORSConfig{AllowedOrigins: []string{"https://example.com"}}
	handler := cors(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("preflight should not reach the next handler")
	}))

	r := httptest.NewRequest("OPTIONS", "/services", nil)
	r.Header.Set("Origin", "https://example.com")
	r.Header.Set("Access-Control-Request-Method", "PATCH")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if w.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204", w.Code)
	}
	if got := w.Header().Get("Access-Control-Allow-Methods"); got == "" {
		t.Error("expected Allow-Methods on preflight")
	}
	if got := w.Header().Get("Access-Control-Allow-Headers"); got == "" {
		t.Error("expected Allow-Headers on preflight")
	}
	if got := w.Header().Get("Access-Control-Max-Age"); got != "86400" {
		t.Errorf("Max-Age = %q, want %q", got, "86400")
	}
}

func TestCORS_NoOriginHeader(t *testing.T) {
	cfg := &CORSConfig{AllowedOrigins: []string{"*"}}
	handler := cors(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	r := httptest.NewRequest("GET", "/nodes", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("expected no ACAO without Origin header, got %q", got)
	}
}

// TestCORSAllowsMCPRequestHeaders — a browser-based MCP host cannot send the
// headers 2026-07-28 requires on every POST unless preflight allows them.
// Mcp-Session-Id covers legacy clients, which carry it on every request after
// the initialize handshake.
func TestCORSAllowsMCPRequestHeaders(t *testing.T) {
	handler := cors(&CORSConfig{AllowedOrigins: []string{"https://host.example"}})(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	)

	req := httptest.NewRequest(http.MethodOptions, "/mcp", nil)
	req.Header.Set("Origin", "https://host.example")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "mcp-method,mcp-name,mcp-protocol-version")

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	allowed := strings.ToLower(w.Header().Get("Access-Control-Allow-Headers"))
	for _, header := range []string{"mcp-method", "mcp-name", "mcp-protocol-version", "mcp-session-id"} {
		if !strings.Contains(allowed, header) {
			t.Errorf("preflight does not allow %q (got %q)", header, allowed)
		}
	}
}

// A browser client can send every header the API reads and read every one it
// writes beyond the CORS-safelisted few.
func TestCORSCoversTheAPIsOwnHeaders(t *testing.T) {
	handler := cors(&CORSConfig{AllowedOrigins: []string{"https://host.example"}})(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	)

	req := httptest.NewRequest(http.MethodOptions, "/services/abc/env", nil)
	req.Header.Set("Origin", "https://host.example")
	req.Header.Set("Access-Control-Request-Method", "PATCH")

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	allowed := strings.Split(strings.ToLower(w.Header().Get("Access-Control-Allow-Headers")), ", ")
	for _, header := range []string{
		"if-match", "if-none-match", "if-modified-since", "if-range",
		"prefer", "range", "last-event-id",
	} {
		if !slices.Contains(allowed, header) {
			t.Errorf("preflight does not allow %q (got %q)", header, allowed)
		}
	}

	exposed := strings.Split(strings.ToLower(w.Header().Get("Access-Control-Expose-Headers")), ", ")
	for _, header := range []string{
		"accept-patch", "accept-ranges", "content-range", "content-disposition", "link-template",
		"deprecation", "preference-applied", "revoked-grants", "www-authenticate",
	} {
		if !slices.Contains(exposed, header) {
			t.Errorf("%q is not exposed (got %q)", header, exposed)
		}
	}
}

// TestCORSExposesSessionHeader — a legacy browser client reads its session ID
// off the initialize response, which it cannot do unless the header is exposed.
func TestCORSExposesSessionHeader(t *testing.T) {
	handler := cors(&CORSConfig{AllowedOrigins: []string{"https://host.example"}})(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	)

	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Origin", "https://host.example")

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	exposed := strings.ToLower(w.Header().Get("Access-Control-Expose-Headers"))
	if !strings.Contains(exposed, "mcp-session-id") {
		t.Errorf("Mcp-Session-Id not exposed to cross-origin scripts (got %q)", exposed)
	}
}

// RFC 9700 §2.6 forbids CORS at the authorization endpoint: the client reaches
// it by redirecting the user agent, never by fetch, so reflecting an origin
// there only lets a page on it read the consent form and the CSRF nonce in it.
func TestCORSIsNotOfferedAtTheAuthorizationEndpoint(t *testing.T) {
	spec.Satisfies(t, "oauth/rfc9700/no-cors-at-the-authorization-endpoint")

	const origin = "https://example.com"

	cfg := &CORSConfig{AllowedOrigins: []string{origin}}
	handler := cors(cfg)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	refused := map[string]*http.Request{
		"a consent request": httptest.NewRequest(
			"GET", "/oauth/authorize?response_type=code", nil),
		"a decision":            httptest.NewRequest("POST", "/oauth/authorize", nil),
		"the preflight for one": httptest.NewRequest("OPTIONS", "/oauth/authorize", nil),
	}
	refused["the preflight for one"].Header.Set("Access-Control-Request-Method", "POST")

	for name, r := range refused {
		t.Run(name, func(t *testing.T) {
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)

			for _, header := range []string{
				"Access-Control-Allow-Origin",
				"Access-Control-Allow-Methods",
				"Access-Control-Expose-Headers",
			} {
				if got := w.Header().Get(header); got != "" {
					t.Errorf("%s = %q, want nothing at the authorization endpoint", header, got)
				}
			}
		})
	}

	// The allowlist still works everywhere else, so the assertions above are
	// about this endpoint rather than about CORS being off.
	r := httptest.NewRequest("GET", "/api/services", nil)
	r.Header.Set("Origin", origin)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != origin {
		t.Errorf("ACAO = %q on an ordinary endpoint, want %q", got, origin)
	}
}

// The same rule through the assembled router, which is the only place the
// spellings the endpoint answers to are all reachable: a base path, and an
// extension suffix negotiate strips on the way in.
func TestTheAuthorizationEndpointReflectsNoOriginAtAnySpelling(t *testing.T) {
	spec.Satisfies(t, "oauth/rfc9700/no-cors-at-the-authorization-endpoint")

	for _, basePath := range []string{"", "/a/b"} {
		for _, suffix := range []string{"", ".html", ".json"} {
			t.Run(basePath+"/oauth/authorize"+suffix, func(t *testing.T) {
				router := newTestRouterWithConfig(
					t,
					[]routerOption{
						withBasePath(basePath),
						withOAuthRoutes(basePath),
						withCORS("https://example.com"),
					},
					withCache(cache.New(nil)),
				)

				r := httptest.NewRequest(
					http.MethodGet,
					basePath+"/oauth/authorize"+suffix+"?response_type=code",
					nil,
				)
				r.Header.Set("Origin", "https://example.com")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, r)

				if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
					t.Errorf("ACAO = %q, want none at the authorization endpoint", got)
				}
			})
		}
	}
}

func TestCORSVariesOnOriginWhenItGrantsNothing(t *testing.T) {
	router := newTestRouterWithConfig(
		t,
		[]routerOption{withCORS("https://good.example")},
		withCache(cache.New(nil)),
	)

	for _, origin := range []string{"", "https://evil.example"} {
		req := httptest.NewRequest("GET", "/nodes", nil)
		req.Header.Set("Accept", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if !slices.Contains(w.Header().Values("Vary"), "Origin") {
			t.Errorf(
				"origin %q: Vary = %v, want it to include Origin",
				origin,
				w.Header().Values("Vary"),
			)
		}
	}
}
