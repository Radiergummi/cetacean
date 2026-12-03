package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/radiergummi/cetacean/internal/auth"
	"github.com/radiergummi/cetacean/internal/cluster"
	"github.com/radiergummi/cetacean/internal/config"
)

// AcceptPatch is the Accept-Patch header value for endpoints that support both
// JSON Patch (RFC 6902) and JSON Merge Patch (RFC 7396).
const AcceptPatch = "application/json-patch+json, application/merge-patch+json"

// AcceptMergePatch is the Accept-Patch header value for endpoints that only
// support JSON Merge Patch (RFC 7396).
const AcceptMergePatch = "application/merge-patch+json"

// tieredChain is a write route's middleware at one operations level. Its
// handlers carry that level, so the router records what each write route needs
// and Allow is read off the routes instead of a list kept beside them.
type tieredChain struct {
	gates      Chain // the authorization gates, which run first
	chain      Chain
	level      config.OperationsLevel
	permits    func(*http.Request) bool // whether the caller holds the write grant
	noContent  bool
	bodyAlways bool
	patchTypes []string // what the handler accepts; nil when it refuses nothing
	plainJSON  bool     // a PATCH body decoded as plain JSON, whatever its type
}

func (h *Handlers) tiered(
	resource func(*http.Request) string,
	level config.OperationsLevel,
) tieredChain {
	return tieredChain{
		gates: NewChain(h.requireWriteACL(resource), h.requireLevel(level), attributeWrite),
		level: level,
		permits: func(r *http.Request) bool {
			return h.acl.Can(auth.IdentityFromContext(r.Context()), "write", resource(r))
		},
	}
}

// operation is tiered at the level the shared table gives each operation.
func (h *Handlers) operation(
	resource func(*http.Request) string,
) func(cluster.Operation) tieredChain {
	return func(op cluster.Operation) tieredChain { return h.tiered(resource, op.Tier()) }
}

func (c tieredChain) Append(constructors ...Constructor) tieredChain {
	c.chain = c.chain.Append(constructors...)

	return c
}

// AnswersWithABody marks a write that sends its body whatever the Prefer
// header asks, so return=minimal does not lift its Accept check.
func (c tieredChain) AnswersWithABody() tieredChain {
	c.bodyAlways = true

	return c
}

// TakesJSONPatch marks a PATCH route whose handler parses JSON Patch as well
// as a merge patch.
func (c tieredChain) TakesJSONPatch() tieredChain {
	c.patchTypes = []string{"application/json-patch+json", AcceptMergePatch}

	return c
}

// TakesMergePatch marks a PATCH route whose handler refuses anything but a
// merge patch.
func (c tieredChain) TakesMergePatch() tieredChain {
	c.patchTypes = []string{AcceptMergePatch}

	return c
}

// TakesPlainJSON marks a PATCH route whose handler decodes plain JSON and
// checks no media type, so conditional refuses none before its preconditions.
func (c tieredChain) TakesPlainJSON() tieredChain {
	c.plainJSON = true

	return c
}

// AnswersNoContent marks a write that only ever answers 204, which has no
// representation for Accept to refuse.
func (c tieredChain) AnswersNoContent() tieredChain {
	c.noContent = true

	return c
}

// ThenFunc runs the gates, then the Accept check, then the rest, so a caller
// the gates refuse hears that first and nothing runs on a refused Accept.
func (c tieredChain) ThenFunc(fn http.HandlerFunc) http.Handler {
	chain := c.gates
	if !c.noContent {
		chain = chain.Append(acceptsJSONAnswer(c.bodyAlways))
	}
	if c.patchTypes != nil {
		chain = chain.Append(declaresPatchTypes(c.patchTypes))
	}

	acceptPatch := strings.Join(c.patchTypes, ", ")
	if c.plainJSON {
		acceptPatch = "application/json"
	}

	return tieredHandler{
		chain.Append(c.chain.constructors...).ThenFunc(fn), c.level, acceptPatch, c.permits,
	}
}

// patchTypesKey carries the media types a PATCH route takes, for conditional.
type patchTypesKey struct{}

func declaresPatchTypes(accepted []string) Constructor {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), patchTypesKey{}, accepted)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// acceptsJSONAnswer refuses a write whose JSON answer the client would not
// accept, unless it asked for no body and this write then sends none: one
// that waits or answers asynchronously may still send a 202 with a body.
func acceptsJSONAnswer(bodyAlways bool) Constructor {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, waits := preferWait(r)
			bodiless := !bodyAlways && preferMinimal(r) && !waits && !preferRespondAsync(r)

			if !bodiless && !acceptable(r, ContentTypeJSON) && !acceptsProblem(r) {
				notAcceptable(w, r, "application/json")
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// acceptsProblem reports whether Accept names application/problem+json, which
// a write's JSON answer is close enough to serve a client asking only for it.
func acceptsProblem(r *http.Request) bool {
	for _, accepted := range parseAcceptRanges(r.Header.Get("Accept")) {
		if accepted.q > 0 && strings.EqualFold(accepted.typ, "application") &&
			strings.EqualFold(accepted.subtype, "problem+json") {
			return true
		}
	}

	return false
}

type tieredHandler struct {
	http.Handler
	level       config.OperationsLevel
	acceptPatch string
	permits     func(*http.Request) bool
}

type tieredRoute struct {
	method, path string
	level        config.OperationsLevel
	acceptPatch  string
	permits      func(*http.Request) bool
}

// routeTable is a router built without dependencies, for its routes alone.
// Which routes exist and the level each needs does not vary with configuration,
// and handlers called without a router in front of them answer Allow as well.
func routeTable() *routeRecorder {
	routeTableOnce.Do(func() {
		_, routeTableRoutes = newRouter(RouterConfig{
			Handlers:     &Handlers{},
			AuthProvider: &auth.NoneProvider{},
			OpenAPISpec:  []byte("{}"),
			AsyncAPISpec: []byte("{}"),
		})
	})

	return routeTableRoutes
}

var (
	routeTableOnce   sync.Once
	routeTableRoutes *routeRecorder
)

var writeMethods = []string{"PUT", "POST", "PATCH", "DELETE"}

// routedWrites matches r against the routes once. Its methods list GET, HEAD
// and every write method routed at the matched path that the caller's level
// reaches; below, only when asked for, names the sub-resources directly under
// it that route one.
func (h *Handlers) routedWrites(r *http.Request, withBelow bool) offeredWrites {
	routes := routeTable()
	_, pattern := routes.mux.Handler(r)
	_, path, routed := strings.Cut(pattern, " ")
	offer := offeredWrites{methods: []string{"GET", "HEAD"}}
	if !routed {
		return offer
	}
	level := h.levelFor(r)

	offered := make(map[string]bool)
	below := path + "/"
	for _, route := range routes.tiered {
		if level < route.level || !slices.Contains(writeMethods, route.method) {
			continue
		}
		if route.path == path {
			offered[route.method] = true
			if route.method == http.MethodPatch {
				offer.acceptPatch = route.acceptPatch
			}
		} else if !withBelow {
			continue
		} else if name, ok := strings.CutPrefix(route.path, below); ok &&
			!strings.ContainsAny(name, "/{") && !slices.Contains(offer.below, name) {
			offer.below = append(offer.below, name)
		}
	}

	for _, method := range writeMethods {
		if offered[method] {
			offer.methods = append(offer.methods, method)
		}
	}

	return offer
}

// offeredWrites is what routedWrites found: the methods for Allow, the
// Accept-Patch of the PATCH among them, and the writable sub-resources.
type offeredWrites struct {
	methods, below []string
	acceptPatch    string
}

const varyIdentity = "Authorization, Cookie"

// varyByIdentity marks a response as per-caller; every ACL-filtered response
// owes it. Add rather than Set, to extend a Vary another layer already wrote —
// but only once, since the setAllow* seams, requireAnyGrant and the feed
// renderers all call it and overlap.
func varyByIdentity(w http.ResponseWriter) {
	if slices.Contains(w.Header().Values("Vary"), varyIdentity) {
		return
	}

	w.Header().Add("Vary", varyIdentity)
}

// setAllow sets a detail endpoint's Allow from the operations level and the
// caller's write grant, and links each sub-resource the caller may write.
func (h *Handlers) setAllow(
	w http.ResponseWriter,
	r *http.Request,
	resourceType, resourceName string,
) {
	if !h.acl.Can(auth.IdentityFromContext(r.Context()), "write", resourceType+":"+resourceName) {
		writeAllow(w, readOnly)
		return
	}

	offer := h.routedWrites(r, true)
	writeAllow(w, offer)

	self := absPath(r.Context(), r.URL.EscapedPath())
	var links []string
	for _, name := range offer.below {
		links = append(links, fmt.Sprintf(`<%s/%s>; rel="edit"`, self, name))
	}
	if len(links) > 0 {
		w.Header().Add("Link", strings.Join(links, ", "))
	}
}

// setAllowSubResource sets the Allow header for a sub-resource endpoint.
func (h *Handlers) setAllowSubResource(
	w http.ResponseWriter,
	r *http.Request,
	resourceExpr string,
) {
	offer := readOnly
	if h.acl.Can(auth.IdentityFromContext(r.Context()), "write", resourceExpr) {
		offer = h.routedWrites(r, false)
	}
	writeAllow(w, offer)
}

var readOnly = offeredWrites{methods: []string{"GET", "HEAD"}}

// allowReads is the Allow of an endpoint no write is routed at. It does not
// vary by caller, so it adds no Vary; a handler with writes overwrites it.
func allowReads(w http.ResponseWriter) {
	w.Header().Set("Allow", "GET, HEAD")
}

// jsonOnly serves next, a read that sends only JSON, to a client that takes it.
func jsonOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !acceptable(r, ContentTypeJSON) {
			notAcceptable(w, r, "application/json")
			return
		}

		allowReads(w)
		next(w, r)
	}
}

// writeAllow writes Allow, and Accept-Patch when the methods take a PATCH.
func writeAllow(w http.ResponseWriter, offer offeredWrites) {
	w.Header().Set("Allow", strings.Join(offer.methods, ", "))
	varyByIdentity(w)

	if offer.acceptPatch != "" {
		w.Header().Set("Accept-Patch", offer.acceptPatch)
	}
}

// createsByName lists the types whose create checks the write grant on the
// created name, so any write grant naming the type may allow one; the rest
// need it type-wide.
var createsByName = map[string]bool{"config": true, "secret": true}

// setAllowList sets the Allow header for list endpoints.
func (h *Handlers) setAllowList(w http.ResponseWriter, r *http.Request, resourceType string) {
	offer := readOnly
	if h.grantsCreate(r, resourceType) {
		offer = h.routedWrites(r, false)
	}
	writeAllow(w, offer)
}

// mayCreate is the write grant a create of a config or secret takes, as the
// list's Allow reads it; the type is the path's first segment.
func (h *Handlers) mayCreate(r *http.Request) bool {
	root, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")

	return h.grantsCreate(r, strings.TrimSuffix(root, "s"))
}

func (h *Handlers) grantsCreate(r *http.Request, resourceType string) bool {
	id := auth.IdentityFromContext(r.Context())

	return h.acl.Can(id, "write", resourceType+":*") ||
		createsByName[resourceType] && grantsWriteOnType(h.acl.PermissionsFor(id), resourceType)
}

// grantsWriteOnType reports whether a grant pattern names the type itself. A
// stack grant implies the stack's configs and secrets, but a new one belongs
// to no stack, so it cannot permit the create.
func grantsWriteOnType(patterns map[string][]string, resourceType string) bool {
	for pattern, permissions := range patterns {
		if strings.HasPrefix(pattern, resourceType+":") && slices.Contains(permissions, "write") {
			return true
		}
	}

	return false
}
