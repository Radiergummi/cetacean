package api

import (
	"context"
	"net/http"
	"net/http/pprof"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/radiergummi/cetacean/internal/api/problem"
	"github.com/radiergummi/cetacean/internal/api/sse"
	"github.com/radiergummi/cetacean/internal/auth"
	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/cluster"
	"github.com/radiergummi/cetacean/internal/config"
	"github.com/radiergummi/cetacean/internal/metrics"
	"github.com/radiergummi/cetacean/internal/prometheus"
)

// Resyncer triggers a manual full re-fetch of cluster state. Backed by the
// watcher's Resync method. Decoupled as an interface so the api package
// stays free of docker-package imports.
type Resyncer interface {
	Resync(ctx context.Context) error
}

// ResourceRefresher re-reads a single resource from the engine into the cache,
// decoupled for the same reason Resyncer is. If-Match needs it: the cache trails
// the event stream while writers apply against the engine, so a validator
// compared against the cache describes a moment the engine has moved past.
type ResourceRefresher interface {
	Refresh(ctx context.Context, kind, id string) error
}

// LivenessReporter answers whether the cache is still being kept current.
// Backed by the watcher's Liveness method, decoupled like Resyncer.
type LivenessReporter interface {
	Liveness() (connected bool, lastSync time.Time)
}

// RouterConfig holds all dependencies and options for NewRouter.
type RouterConfig struct {
	Handlers          *Handlers
	Broadcaster       *sse.Broadcaster
	MetricsProxy      *prometheus.Proxy
	SPA               http.Handler
	OpenAPISpec       []byte
	AsyncAPISpec      []byte
	ScalarJS          []byte
	EnablePprof       bool
	EnableSelfMetrics bool
	// EnableVersionCheck serves /-/docker-latest-version, which calls GitHub.
	EnableVersionCheck bool
	AuthProvider       auth.Provider
	BasePath           string
	PublicURL          string

	// Hosts are the names a request's Host may carry; main.go builds the one
	// set /mcp's own guard reads too.
	Hosts auth.HostSet

	CORS       *CORSConfig
	TLSEnabled bool

	// InlineScriptHashes are CSP `'sha256-…'` tokens for the SPA's inline
	// scripts, from InlineScriptHashes. Empty means no inline script runs.
	InlineScriptHashes []string

	TrustedProxies []netip.Prefix

	// ForwardedHeaders names the forwarding header family TrustedProxies write.
	ForwardedHeaders config.ForwardedHeaders

	Resyncer Resyncer

	// Liveness backs the watcher block on /-/health.
	Liveness LivenessReporter

	// Refresher makes one resource current before its If-Match precondition is
	// evaluated. Leaving it nil evaluates against the cache as it stands, which
	// is what a test with no engine behind it wants.
	Refresher ResourceRefresher

	// MCPHandler, when non-nil, is mounted at {BasePath}/mcp. main.go builds
	// it from internal/mcp; the api package stays decoupled from mcp-go.
	MCPHandler http.Handler

	// OAuthRoutes, when non-nil, registers the OAuth 2.1 authorization server
	// endpoints (/.well-known/*, /oauth/*) on the mux. Wired by main.go from
	// internal/oauth.
	OAuthRoutes func(mux *http.ServeMux, basePath string)

	// APITokens lets the auth middleware accept a bearer token this deployment's
	// authorization server issued for the API. Its zero value accepts none, which
	// is every deployment that runs no such server or has oauth.api_tokens off.
	APITokens auth.APITokens

	// TokenRevoker serves DELETE /tokens/{subject}, which withdraws every
	// client a user authorized. Nil without an authorization server, and then
	// the route answers 404, as for a resource that is not there.
	TokenRevoker TokenRevoker
}

// TokenRevoker withdraws the grants the authorization server issued a subject.
type TokenRevoker interface {
	RevokeSubject(subject string) int
}

// listFeeds builds feedHandlers for a resource list endpoint. Every one of
// them renders its rows as CSV.
func (h *Handlers) listFeeds(title string, eventType cache.EventType) feedHandlers {
	return feedHandlers{
		atom:      h.feedListHandler(title, eventType, renderAtom),
		jsonFeed:  h.feedListHandler(title, eventType, renderJSONFeed),
		csv:       true,
		csvParams: listCSVParams,
	}
}

// searchFeeds builds feedHandlers for the search endpoint.
func (h *Handlers) searchFeeds() feedHandlers {
	return feedHandlers{
		atom:        h.feedSearchHandler(renderAtom),
		jsonFeed:    h.feedSearchHandler(renderJSONFeed),
		queryParams: searchFeedParams,
	}
}

// detailFeeds builds feedHandlers for a resource detail endpoint.
func (h *Handlers) detailFeeds(
	eventType cache.EventType,
	idParam string,
	nameFunc func(id string) string,
) feedHandlers {
	return feedHandlers{
		atom:     h.feedDetailHandler(eventType, idParam, nameFunc, renderAtom),
		jsonFeed: h.feedDetailHandler(eventType, idParam, nameFunc, renderJSONFeed),
	}
}

// taskDetailFeeds titles a task's feed with its name, which is its service's,
// so the name is built per request against the caller's grants.
func (h *Handlers) taskDetailFeeds() feedHandlers {
	perRequest := func(render feedRenderer) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			canRead := h.readChecker(r)
			name := func(id string) string { return cluster.ReadableTaskName(h.cache, id, canRead) }
			h.feedDetailHandler(cache.EventTask, "id", name, render)(w, r)
		}
	}

	return feedHandlers{atom: perRequest(renderAtom), jsonFeed: perRequest(renderJSONFeed)}
}

// routeRecorder is the mux NewRouter registers on: an http.ServeMux that also
// remembers its patterns, which the stdlib cannot enumerate, so the routes can
// be held against api/openapi.yaml. Routes the auth provider and OAuth server
// register on the wrapped mux are not recorded; the spec does not describe them.
type routeRecorder struct {
	mux      *http.ServeMux
	patterns []string
	tiered   []tieredRoute
}

func (r *routeRecorder) Handle(pattern string, handler http.Handler) {
	r.patterns = append(r.patterns, pattern)
	if gated, ok := handler.(tieredHandler); ok {
		method, path, _ := strings.Cut(pattern, " ")
		route := tieredRoute{method, path, gated.level, "", gated.permits}
		if method == http.MethodPatch {
			if gated.acceptPatch == "" {
				panic("PATCH route " + path + " declares no media types")
			}
			route.acceptPatch = gated.acceptPatch
		}
		r.tiered = append(r.tiered, route)
	}
	r.mux.Handle(pattern, handler)
}

func (r *routeRecorder) HandleFunc(
	pattern string,
	handler func(http.ResponseWriter, *http.Request),
) {
	r.patterns = append(r.patterns, pattern)
	r.mux.HandleFunc(pattern, handler)
}

func (r *routeRecorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mux.ServeHTTP(w, req)
}

// route returns the pattern the mux matches this request against, empty when
// none does. It covers the routes another component registered directly on the
// wrapped mux as well, which the recorded list does not.
func (r *routeRecorder) route(req *http.Request) string {
	_, pattern := r.mux.Handler(req)

	return pattern
}

// serves reports whether a route of its own answers req, rather than the
// catch-all standing behind every path no route claims.
func (r *routeRecorder) serves(req *http.Request) bool {
	pattern := r.route(req)

	return pattern != "" && pattern != "/"
}

// allows lists the methods a route of its own answers at req's path, and
// OPTIONS, which the catch-all answers for every such path.
func (r *routeRecorder) allows(req *http.Request) []string {
	var methods []string

	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"} {
		probe := req.Clone(req.Context())
		probe.Method = method

		if r.serves(probe) {
			methods = append(methods, method)
		}
	}

	if len(methods) == 0 {
		return nil
	}

	return append(methods, http.MethodOptions)
}

// open is allows less the writes level or the caller's write grant closes, as
// a GET's Allow leaves them out, with the Accept-Patch of a PATCH among them.
func (r *routeRecorder) open(
	req *http.Request,
	level config.OperationsLevel,
) (methods []string, acceptPatch string) {
	for _, method := range r.allows(req) {
		probe := req.Clone(req.Context())
		probe.Method = method
		pattern := r.route(probe)
		_, path, _ := strings.Cut(pattern, " ")

		idx := slices.IndexFunc(r.tiered, func(route tieredRoute) bool {
			return route.method == method && route.path == path
		})
		if idx >= 0 {
			route := r.tiered[idx]
			if level < route.level || !route.permits(withPathValues(probe, path)) {
				continue
			}
			if method == http.MethodPatch {
				acceptPatch = route.acceptPatch
			}
		}

		methods = append(methods, method)
	}

	return methods, acceptPatch
}

// withPathValues sets on req the values the wildcards of path name, which
// ServeMux.Handler matches without setting.
func withPathValues(req *http.Request, path string) *http.Request {
	segments := strings.Split(strings.Trim(req.URL.EscapedPath(), "/"), "/")
	for i, part := range strings.Split(strings.Trim(path, "/"), "/") {
		name, ok := strings.CutPrefix(part, "{")
		if !ok || i >= len(segments) {
			continue
		}
		name = strings.TrimSuffix(name, "}")

		value := segments[i]
		if rest, wild := strings.CutSuffix(name, "..."); wild {
			name, value = rest, strings.Join(segments[i:], "/")
		}
		if unescaped, err := url.PathUnescape(value); err == nil {
			req.SetPathValue(name, unescaped)
		}
	}

	return req
}

func NewRouter(cfg RouterConfig) http.Handler {
	handler, _ := newRouter(cfg)

	return handler
}

// newRouter assembles the router and returns the routes it registered beside
// it. Production calls NewRouter and drops the second value; the spec-parity
// test and the Allow header read it.
func newRouter(cfg RouterConfig) (http.Handler, *routeRecorder) {
	h := cfg.Handlers
	h.refresher = cfg.Refresher
	h.liveness = cfg.Liveness
	h.execOrigins = trustedOrigins(cfg.CORS, cfg.PublicURL)
	if cfg.Broadcaster != nil {
		cfg.Broadcaster.SetBasePath(cfg.BasePath)
	}

	mux := &routeRecorder{mux: http.NewServeMux()}
	rt := routes{h: h, mux: mux, cfg: cfg}
	rt.meta()
	rt.docs()
	rt.events()
	rt.cluster()
	rt.plugins()
	rt.nodes()
	rt.services()
	rt.tasks()
	rt.exec()
	rt.stacks()
	rt.configs()
	rt.secrets()
	rt.networks()
	rt.volumes()
	rt.views()
	rt.annotations()
	rt.mounts()
	rt.fallback()

	stack := NewChain(
		requestID,
		realIP(cfg.TrustedProxies, cfg.ForwardedHeaders),
		recovery,
		securityHeaders(cfg.TLSEnabled, cfg.InlineScriptHashes),
		// Ahead of every middleware that decides by path: each spelling it
		// canonicalises names the same resource, and a rule matching the path
		// it came in on answers /-/resync.json differently from /-/resync.
		cleanPaths,
		hostGuard(cfg.Hosts),
		negotiate,
		cors(cfg.CORS),
		crossOriginProtection(cfg.CORS, cfg.PublicURL),
		auth.Middleware(cfg.AuthProvider, cfg.APITokens),
		h.suffixedNames,
		requireReady(h, mux),
		discoveryLinks,
		requestLogger,
		// Innermost, so requestLogger and the metrics see the redirects it answers
		// itself instead of calling through. After requireReady, because an unfilled
		// cache resolves every name to nothing, and ENG001 is more honest than
		// reporting the resource missing.
		h.canonicalIdentifier,
	)

	return publicURLMiddleware(
		cfg.PublicURL,
		basePathMiddleware(cfg.BasePath, mux, stack.Then(mux)),
	), mux
}

// routes registers the API one area at a time. Each method binds mux as a
// local because internal/contract inventories the routes by parsing this file
// for registrations on an identifier named mux.
type routes struct {
	h   *Handlers
	mux *routeRecorder
	cfg RouterConfig
}

// createOp gates a create, which checks the write grant on the name it
// creates in the handler.
func (rt routes) createOp(op cluster.Operation) tieredChain {
	return tieredChain{
		gates:   NewChain(rt.h.requireLevel(op.Tier()), attributeWrite),
		level:   op.Tier(),
		permits: rt.h.mayCreate,
	}
}

// meta registers the authentication routes, the meta endpoints under /-/, and metrics.
func (rt routes) meta() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	cfg := rt.cfg
	authProvider := rt.cfg.AuthProvider
	metricsProxy := rt.cfg.MetricsProxy

	authProvider.RegisterRoutes(mux.mux)
	mux.HandleFunc(
		"GET /auth/whoami",
		auth.WhoamiHandler(authProvider, cfg.APITokens, writeIdentityJSONLD),
	)

	// Meta endpoints (no content negotiation, no discovery links)
	mux.HandleFunc("GET /-/health", h.HandleHealth)
	mux.HandleFunc("GET /-/ready", h.HandleReady)
	if cfg.EnableVersionCheck {
		mux.HandleFunc("GET /-/docker-latest-version", h.HandleDockerLatestVersion)
	}
	mux.HandleFunc("GET /-/licenses", HandleLicenses)
	mux.HandleFunc("GET /-/licenses/texts/{id}", HandleLicenseText)
	mux.HandleFunc("GET /-/notices", HandleNotices)
	// Canonical URL is /-/sbom.cdx.json; the negotiate middleware strips the
	// .json suffix before dispatch, so the mux route omits it.
	mux.HandleFunc("GET /-/sbom.cdx", HandleSBOM)
	if cfg.EnableSelfMetrics {
		mux.Handle("GET /-/metrics", metrics.Handler())
	}
	if cfg.Resyncer != nil {
		// Authenticated and grant-gated but not tiered: the one /-/ route
		// auth's isExempt does not exempt, since each call sweeps the Docker API.
		// The operations level gates changes to the cluster, and a resync only
		// re-reads it, so a read-only deployment keeps the refresh button.
		mux.HandleFunc("POST /-/resync", h.withAnyGrant(HandleResync(cfg.Resyncer)))
	}
	// Metrics (content-negotiated: JSON → proxy, SSE → stream, HTML → SPA)
	mux.HandleFunc("GET /metrics/status", h.HandleMonitoringStatus)
	mux.HandleFunc(
		"GET /metrics/labels",
		jsonOnly(h.withReadEverything(metricsProxy.HandleMetricsLabels)),
	)
	mux.HandleFunc(
		"GET /metrics/labels/{name}",
		jsonOnly(h.withReadEverything(metricsProxy.HandleMetricsLabelValues)),
	)
	mux.HandleFunc("GET /metrics", contentNegotiatedWithSSE(
		h.withReadEverything(metricsProxy.HandleMetrics),
		h.HandleMetricsStream,
		feedHandlers{},
		spa,
	))
}

// docs registers the API's descriptions, JSON-LD context, discovery documents
// and error catalogue.
func (rt routes) docs() {
	mux, spa := rt.mux, rt.cfg.SPA
	cfg := rt.cfg

	// API documentation (content-negotiated)
	apiDoc, openAPIYAML := HandleAPIDoc(cfg.OpenAPISpec, cfg.BasePath)
	mux.HandleFunc("GET /api", apiDoc)
	mux.HandleFunc("GET "+openAPIYAMLPath, openAPIYAML)
	mux.HandleFunc("GET /api/scalar.js", HandleScalarJS(cfg.ScalarJS))
	mux.HandleFunc("GET /api/context.jsonld", HandleContext)
	asyncAPI, asyncAPIYAML := HandleAsyncAPI(cfg.AsyncAPISpec)
	mux.HandleFunc("GET "+asyncAPIPath, asyncAPI)
	mux.HandleFunc("GET "+asyncAPIYAMLPath, asyncAPIYAML)
	mux.HandleFunc("GET "+openSearchPath, HandleOpenSearch)
	mux.HandleFunc("GET "+apiCatalogPath, HandleAPICatalog(catalogMounts{
		mcp:           cfg.MCPHandler != nil,
		oauthMetadata: cfg.OAuthRoutes != nil,
		apiTokens:     cfg.APITokens.Verifier != nil,
	}))
	mux.HandleFunc("GET /api/errors", contentNegotiated(HandleErrorIndex, feedHandlers{}, spa))
	mux.HandleFunc(
		"GET /api/errors/{code}",
		contentNegotiated(HandleErrorDetail, feedHandlers{}, spa),
	)
}

// events registers the cluster-wide event stream and its feeds.
func (rt routes) events() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	b := rt.cfg.Broadcaster

	// SSE events
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		r, ct := choose(
			r,
			nil,
			ContentTypeSSE, ContentTypeHTML, ContentTypeAtom, ContentTypeJSONFeed,
		)

		switch ct {
		case ContentTypeSSE:
			b.ServeSSE(w, r, h.aclMatchWrap(r, sse.TypesFilter(r)), sse.ReplayAll)
		case ContentTypeAtom:
			h.handleFeedHistory(w, r, renderAtom)
		case ContentTypeJSONFeed:
			h.handleFeedHistory(w, r, renderJSONFeed)
		case ContentTypeHTML:
			spa.ServeHTTP(w, r)
		default:
			notAcceptable(
				w, r,
				"text/event-stream, text/html, application/atom+xml, application/feed+json",
			)
		}
	})
}

// cluster registers the cluster and swarm routes, token revocation, and disk usage.
func (rt routes) cluster() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	cfg := rt.cfg
	swarmTier2 := h.tiered(swarmResource, config.OpsConfiguration)
	swarmTier3 := h.tiered(swarmResource, config.OpsImpactful)
	clusterExists := h.unrepresented(subjectExists)

	// Cluster
	mux.HandleFunc("GET /cluster", contentNegotiated(h.HandleCluster, feedHandlers{}, spa))
	mux.HandleFunc(
		"GET /cluster/metrics",
		contentNegotiated(h.HandleClusterMetrics, feedHandlers{}, spa),
	)
	mux.HandleFunc(
		"GET /cluster/capacity",
		contentNegotiated(h.HandleClusterCapacity, feedHandlers{}, spa),
	)
	mux.HandleFunc("GET /swarm", contentNegotiated(h.HandleSwarm, feedHandlers{}, spa))
	mux.Handle(
		"PATCH /swarm/orchestration",
		swarmTier2.Append(clusterExists).
			TakesMergePatch().
			ThenFunc(h.HandlePatchSwarmOrchestration),
	)
	mux.Handle(
		"PATCH /swarm/raft",
		swarmTier2.Append(clusterExists).TakesMergePatch().ThenFunc(h.HandlePatchSwarmRaft),
	)
	mux.Handle(
		"PATCH /swarm/dispatcher",
		swarmTier2.Append(clusterExists).TakesMergePatch().ThenFunc(h.HandlePatchSwarmDispatcher),
	)
	mux.Handle(
		"PATCH /swarm/ca",
		swarmTier3.Append(clusterExists).TakesMergePatch().ThenFunc(h.HandlePatchSwarmCAConfig),
	)
	mux.Handle(
		"PATCH /swarm/encryption",
		swarmTier3.Append(clusterExists).TakesMergePatch().ThenFunc(h.HandlePatchSwarmEncryption),
	)
	mux.Handle(
		"POST /swarm/rotate-token",
		swarmTier3.Append(clusterExists).AnswersNoContent().ThenFunc(h.HandlePostRotateToken),
	)
	mux.Handle(
		"POST /swarm/rotate-unlock-key",
		swarmTier3.Append(clusterExists).AnswersNoContent().ThenFunc(h.HandlePostRotateUnlockKey),
	)
	mux.Handle(
		"POST /swarm/force-rotate-ca",
		swarmTier3.Append(clusterExists).AnswersNoContent().ThenFunc(h.HandlePostForceRotateCA),
	)
	mux.Handle("GET /swarm/unlock-key", swarmTier3.ThenFunc(h.HandleGetUnlockKey))
	mux.Handle(
		"POST /swarm/unlock",
		swarmTier3.Append(clusterExists).AnswersNoContent().ThenFunc(h.HandlePostUnlockSwarm),
	)
	mux.Handle("DELETE /tokens/{subject}",
		swarmTier3.Append(clusterExists).AnswersNoContent().
			ThenFunc(HandleRevokeSubject(cfg.TokenRevoker)))
	mux.HandleFunc("GET /disk-usage", contentNegotiated(h.HandleDiskUsage, feedHandlers{}, spa))
}

// plugins registers the plugin routes.
func (rt routes) plugins() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	pluginACL := pathResource("plugin", "name")
	pluginTier2 := h.tiered(pluginACL, config.OpsConfiguration)
	pluginTier3 := h.tiered(pluginACL, config.OpsImpactful)
	pluginWildTier3 := h.tiered(wildcardResource("plugin"), config.OpsImpactful)
	pluginExists := h.unrepresented(h.pluginRepresentation)
	clusterExists := h.unrepresented(subjectExists)

	// Plugins
	mux.HandleFunc("GET /plugins", contentNegotiated(h.HandleListPlugins, feedHandlers{}, spa))
	mux.HandleFunc("GET /plugins/{name}", contentNegotiated(h.HandleGetPlugin, feedHandlers{}, spa))
	mux.HandleFunc(
		"GET /swarm/plugins",
		contentNegotiated(h.HandleListPlugins, feedHandlers{}, spa),
	)
	mux.Handle(
		"POST /plugins/privileges",
		pluginWildTier3.Append(clusterExists).AnswersWithABody().ThenFunc(h.HandlePluginPrivileges),
	)
	mux.Handle("POST /plugins", pluginWildTier3.AnswersWithABody().ThenFunc(h.HandleInstallPlugin))
	mux.Handle(
		"POST /plugins/{name}/enable",
		pluginTier2.Append(pluginExists).AnswersNoContent().ThenFunc(h.HandleEnablePlugin),
	)
	mux.Handle(
		"POST /plugins/{name}/disable",
		pluginTier2.Append(pluginExists).AnswersNoContent().ThenFunc(h.HandleDisablePlugin),
	)
	mux.Handle("DELETE /plugins/{name}",
		pluginTier3.Append(h.precond(h.pluginRepresentation)).AnswersNoContent().
			ThenFunc(h.HandleRemovePlugin))
	mux.Handle(
		"POST /plugins/{name}/upgrade",
		pluginTier3.Append(pluginExists).ThenFunc(h.HandleUpgradePlugin),
	)
	mux.Handle(
		"PATCH /plugins/{name}/settings",
		pluginTier2.Append(pluginExists).TakesPlainJSON().ThenFunc(h.HandleConfigurePlugin),
	)
}

// nodes registers the node routes.
func (rt routes) nodes() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	nodeACL := h.writeResource("node")
	nodeTier3 := h.tiered(nodeACL, config.OpsImpactful)
	nodeOp := h.operation(nodeACL)
	nodeExists := h.unrepresented(h.nodeRepresentation)

	// Nodes
	mux.HandleFunc(
		"GET /nodes",
		contentNegotiatedWithSSE(
			h.HandleListNodes,
			func(w http.ResponseWriter, r *http.Request) { h.streamList(w, r, cache.EventNode) },
			h.listFeeds("Nodes", cache.EventNode),
			spa,
		),
	)
	mux.HandleFunc(
		"GET /nodes/{id}",
		contentNegotiatedWithSSE(
			h.HandleGetNode,
			func(w http.ResponseWriter, r *http.Request) {
				h.streamResource(w, r, cache.EventNode, r.PathValue("id"))
			},
			h.detailFeeds(cache.EventNode, "id", func(id string) string {
				if n, ok := h.cache.GetNode(id); ok {
					return n.Description.Hostname
				}
				return id
			}),
			spa,
		),
	)
	mux.HandleFunc(
		"GET /nodes/{id}/tasks",
		contentNegotiated(h.HandleNodeTasks, feedHandlers{csv: true}, spa),
	)
	mux.HandleFunc(
		"GET /nodes/{id}/drain-impact",
		contentNegotiated(h.HandleNodeDrainImpact, feedHandlers{}, spa),
	)

	// Node write operations
	mux.Handle(
		"PUT /nodes/{id}/availability",
		nodeOp(cluster.OpUpdateNode).Append(nodeExists).
			ThenFunc(h.HandleUpdateNodeAvailability),
	)
	mux.HandleFunc(
		"GET /nodes/{id}/labels",
		contentNegotiated(h.HandleGetNodeLabels, feedHandlers{}, spa),
	)
	mux.Handle(
		"PATCH /nodes/{id}/labels",
		nodeOp(
			cluster.OpUpdateNodeLabels,
		).Append(h.precond(h.nodeLabelsSpec().representation)).
			TakesJSONPatch().
			ThenFunc(h.HandlePatchNodeLabels),
	)
	mux.HandleFunc(
		"GET /nodes/{id}/role",
		contentNegotiated(h.HandleGetNodeRole, feedHandlers{}, spa),
	)
	mux.Handle("PUT /nodes/{id}/role",
		nodeOp(cluster.OpUpdateNode).Append(h.precond(h.nodeRoleRepresentation)).
			ThenFunc(h.HandleUpdateNodeRole))
	mux.Handle("DELETE /nodes/{id}",
		nodeTier3.Append(h.precondTimed(h.nodeRepresentation, h.nodeModified)).AnswersNoContent().
			ThenFunc(h.HandleRemoveNode))
}

// services registers the service routes.
func (rt routes) services() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	svcACL := h.writeResource("service")
	svcTier2 := h.tiered(svcACL, config.OpsConfiguration)
	svcTier3 := h.tiered(svcACL, config.OpsImpactful)
	svcOp := h.operation(svcACL)
	serviceExists := h.unrepresented(h.serviceRepresentation)

	// Services
	mux.HandleFunc(
		"GET /services",
		contentNegotiatedWithSSE(
			h.HandleListServices,
			h.streamServices,
			h.listFeeds("Services", cache.EventService),
			spa,
		),
	)
	serviceFeeds := h.detailFeeds(cache.EventService, "id", func(id string) string {
		if s, ok := h.cache.GetService(id); ok {
			return s.Spec.Name
		}
		return id
	})
	serviceFeeds.yaml = h.HandleServiceCompose
	mux.HandleFunc(
		"GET /services/{id}",
		contentNegotiatedWithSSE(
			h.HandleGetService,
			func(w http.ResponseWriter, r *http.Request) {
				h.streamResource(w, r, cache.EventService, r.PathValue("id"))
			},
			serviceFeeds,
			spa,
		),
	)
	mux.HandleFunc(
		"GET /services/{id}/tasks",
		contentNegotiated(h.HandleServiceTasks, feedHandlers{csv: true}, spa),
	)
	mux.HandleFunc(
		"GET /services/{id}/logs",
		contentNegotiatedWithSSE(h.HandleServiceLogs, h.HandleServiceLogs, feedHandlers{}, spa),
	)

	// Service write operations — tier 1 (operational)
	mux.Handle(
		"PUT /services/{id}/scale",
		svcOp(cluster.OpScaleService).Append(serviceExists).ThenFunc(h.HandleScaleService),
	)
	mux.Handle(
		"PUT /services/{id}/image",
		svcOp(cluster.OpUpdateServiceImage).Append(serviceExists).
			ThenFunc(h.HandleUpdateServiceImage),
	)
	mux.Handle(
		"POST /services/{id}/rollback",
		svcOp(cluster.OpRollbackService).Append(serviceExists).
			ThenFunc(h.HandleRollbackService),
	)
	mux.Handle(
		"POST /services/{id}/restart",
		svcOp(cluster.OpRestartService).Append(serviceExists).
			ThenFunc(h.HandleRestartService),
	)

	// Service write operations — tier 2 (configuration)
	mux.HandleFunc(
		"GET /services/{id}/env",
		contentNegotiated(h.HandleGetServiceEnv, feedHandlers{}, spa),
	)
	mux.Handle(
		"PATCH /services/{id}/env",
		svcOp(
			cluster.OpUpdateService,
		).Append(h.precond(h.serviceEnvRepresentation)).
			TakesJSONPatch().
			ThenFunc(h.HandlePatchServiceEnv),
	)
	mux.HandleFunc(
		"GET /services/{id}/labels",
		contentNegotiated(h.HandleGetServiceLabels, feedHandlers{}, spa),
	)
	mux.Handle(
		"PATCH /services/{id}/labels",
		svcOp(
			cluster.OpUpdateService,
		).Append(h.precond(h.serviceLabelsSpec().representation)).
			TakesJSONPatch().
			ThenFunc(h.HandlePatchServiceLabels),
	)
	mux.HandleFunc(
		"GET /services/{id}/resources",
		contentNegotiated(h.HandleGetServiceResources, feedHandlers{}, spa),
	)
	mux.Handle("PATCH /services/{id}/resources",
		svcOp(cluster.OpUpdateService).Append(h.precond(h.serviceResourcesRepresentation)).
			TakesMergePatch().ThenFunc(h.HandlePatchServiceResources))
	mux.HandleFunc(
		"GET /services/{id}/healthcheck",
		contentNegotiated(h.HandleGetServiceHealthcheck, feedHandlers{}, spa),
	)
	// One representation, two methods: PUT replaces the healthcheck and PATCH
	// merges into it, but both are conditioned on the same current state.
	svcHealthcheck := svcOp(cluster.OpUpdateService).
		Append(h.precond(h.serviceHealthcheckRepresentation))
	mux.Handle(
		"PUT /services/{id}/healthcheck",
		svcHealthcheck.ThenFunc(h.HandlePutServiceHealthcheck),
	)
	mux.Handle(
		"PATCH /services/{id}/healthcheck",
		svcHealthcheck.TakesMergePatch().ThenFunc(h.HandlePatchServiceHealthcheck),
	)
	mux.HandleFunc(
		"GET /services/{id}/placement",
		contentNegotiated(h.HandleGetServicePlacement, feedHandlers{}, spa),
	)
	mux.Handle("PUT /services/{id}/placement",
		svcOp(cluster.OpUpdateService).Append(h.precond(h.servicePlacementRepresentation)).
			ThenFunc(h.HandlePutServicePlacement))
	mux.HandleFunc(
		"GET /services/{id}/ports",
		contentNegotiated(h.HandleGetServicePorts, feedHandlers{}, spa),
	)
	mux.Handle("PATCH /services/{id}/ports",
		svcOp(cluster.OpUpdateService).Append(h.precond(h.servicePortsRepresentation)).
			TakesMergePatch().ThenFunc(h.HandlePatchServicePorts))
	mux.HandleFunc(
		"GET /services/{id}/update-policy",
		contentNegotiated(h.HandleGetServiceUpdatePolicy, feedHandlers{}, spa),
	)
	mux.Handle(
		"PATCH /services/{id}/update-policy",
		svcOp(cluster.OpUpdateService).Append(h.precond(h.serviceUpdatePolicyRepresentation)).
			TakesMergePatch().ThenFunc(h.HandlePatchServiceUpdatePolicy),
	)
	mux.HandleFunc(
		"GET /services/{id}/rollback-policy",
		contentNegotiated(h.HandleGetServiceRollbackPolicy, feedHandlers{}, spa),
	)
	mux.Handle(
		"PATCH /services/{id}/rollback-policy",
		svcOp(cluster.OpUpdateService).Append(h.precond(h.serviceRollbackPolicyRepresentation)).
			TakesMergePatch().ThenFunc(h.HandlePatchServiceRollbackPolicy),
	)
	mux.HandleFunc(
		"GET /services/{id}/log-driver",
		contentNegotiated(h.HandleGetServiceLogDriver, feedHandlers{}, spa),
	)
	mux.Handle("PATCH /services/{id}/log-driver",
		svcOp(cluster.OpUpdateService).Append(h.precond(h.serviceLogDriverRepresentation)).
			TakesMergePatch().ThenFunc(h.HandlePatchServiceLogDriver))
	mux.HandleFunc(
		"GET /services/{id}/configs",
		contentNegotiated(h.HandleGetServiceConfigs, feedHandlers{}, spa),
	)
	mux.Handle("PATCH /services/{id}/configs",
		svcOp(cluster.OpUpdateServiceConfigs).Append(h.precond(h.serviceConfigsRepresentation)).
			TakesMergePatch().ThenFunc(h.HandlePatchServiceConfigs))
	mux.HandleFunc(
		"GET /services/{id}/secrets",
		contentNegotiated(h.HandleGetServiceSecrets, feedHandlers{}, spa),
	)
	mux.Handle("PATCH /services/{id}/secrets",
		svcOp(cluster.OpUpdateServiceSecrets).Append(h.precond(h.serviceSecretsRepresentation)).
			TakesMergePatch().ThenFunc(h.HandlePatchServiceSecrets))
	mux.HandleFunc(
		"GET /services/{id}/networks",
		contentNegotiated(h.HandleGetServiceNetworks, feedHandlers{}, spa),
	)
	mux.Handle("PATCH /services/{id}/networks",
		svcTier2.Append(h.precond(h.serviceNetworksRepresentation)).
			TakesMergePatch().ThenFunc(h.HandlePatchServiceNetworks))
	mux.HandleFunc(
		"GET /services/{id}/mounts",
		contentNegotiated(h.HandleGetServiceMounts, feedHandlers{}, spa),
	)
	mux.Handle("PATCH /services/{id}/mounts",
		svcOp(cluster.OpUpdateServiceMounts).Append(h.precond(h.serviceMountsRepresentation)).
			TakesMergePatch().ThenFunc(h.HandlePatchServiceMounts))

	mux.HandleFunc(
		"GET /services/{id}/container-config",
		contentNegotiated(h.HandleGetServiceContainerConfig, feedHandlers{}, spa),
	)
	mux.Handle(
		"PATCH /services/{id}/container-config",
		svcOp(cluster.OpUpdateService).Append(h.precond(h.serviceContainerConfigRepresentation)).
			TakesMergePatch().ThenFunc(h.HandlePatchServiceContainerConfig),
	)

	// Service write operations — tier 3 (impactful)
	mux.HandleFunc(
		"GET /services/{id}/mode",
		contentNegotiated(h.HandleGetServiceMode, feedHandlers{}, spa),
	)
	// There is deliberately no PUT: Swarmkit refuses every service mode change
	// with gRPC Unimplemented, which is also why `docker service update` has no
	// --mode flag.
	mux.HandleFunc(
		"GET /services/{id}/endpoint-mode",
		contentNegotiated(h.HandleGetServiceEndpointMode, feedHandlers{}, spa),
	)
	mux.Handle(
		"PUT /services/{id}/endpoint-mode",
		svcTier3.Append(h.precond(h.serviceEndpointModeRepresentation)).
			ThenFunc(h.HandleUpdateServiceEndpointMode),
	)
	mux.Handle(
		"DELETE /services/{id}",
		svcOp(cluster.OpRemoveService).
			Append(h.precondTimed(h.serviceRepresentation, h.serviceModified)).
			AnswersNoContent().
			ThenFunc(h.HandleRemoveService),
	)

	// Image attestations, read from the image's registry on demand.
	mux.HandleFunc("GET /services/{id}/provenance", h.HandleServiceProvenance)
	mux.HandleFunc(
		"GET /services/{id}/sbom",
		h.attestationEndpoint(spa, h.serviceImage, h.writeSBOM,
			ContentTypeJSON, ContentTypeHTML, ContentTypeCSV, ContentTypeSPDX),
	)
	mux.HandleFunc(
		"GET /services/{id}/dockerfile",
		h.attestationEndpoint(spa, h.serviceImage, h.writeDockerfile,
			ContentTypeJSON, ContentTypeHTML, ContentTypePlain),
	)
}

// tasks registers the task routes.
func (rt routes) tasks() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	taskOp := h.operation(h.writeResource("task"))

	// Tasks
	mux.HandleFunc(
		"GET /tasks",
		contentNegotiatedWithSSE(
			h.HandleListTasks,
			func(w http.ResponseWriter, r *http.Request) { h.streamList(w, r, cache.EventTask) },
			h.listFeeds("Tasks", cache.EventTask),
			spa,
		),
	)
	mux.HandleFunc(
		"GET /tasks/{id}",
		contentNegotiatedWithSSE(
			h.HandleGetTask,
			func(w http.ResponseWriter, r *http.Request) {
				h.streamResource(w, r, cache.EventTask, r.PathValue("id"))
			},
			h.taskDetailFeeds(),
			spa,
		),
	)
	mux.HandleFunc(
		"GET /tasks/{id}/logs",
		contentNegotiatedWithSSE(h.HandleTaskLogs, h.HandleTaskLogs, feedHandlers{}, spa),
	)
	mux.Handle("DELETE /tasks/{id}",
		taskOp(cluster.OpRemoveTask).Append(h.precond(h.taskRepresentation)).AnswersNoContent().
			ThenFunc(h.HandleRemoveTask))

	// Image attestations, read from the image's registry on demand.
	mux.HandleFunc("GET /tasks/{id}/provenance", h.HandleTaskProvenance)
	mux.HandleFunc(
		"GET /tasks/{id}/sbom",
		h.attestationEndpoint(spa, h.taskImage, h.writeSBOM,
			ContentTypeJSON, ContentTypeHTML, ContentTypeCSV, ContentTypeSPDX),
	)
	mux.HandleFunc(
		"GET /tasks/{id}/dockerfile",
		h.attestationEndpoint(spa, h.taskImage, h.writeDockerfile,
			ContentTypeJSON, ContentTypeHTML, ContentTypePlain),
	)
}

// exec registers the shell routes, only once SetExec has run. The write grant
// does not cover them: each is gated on the exec grant instead.
func (rt routes) exec() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	if h.exec == nil {
		return
	}

	execOp := func(op cluster.Operation, permits func(*http.Request) bool) tieredChain {
		return tieredChain{
			gates:   NewChain(h.requireLevel(op.Tier()), attributeWrite),
			level:   op.Tier(),
			permits: permits,
		}
	}
	// Opening checks the level in execDecision instead, which audits the refusal.
	openExec := tieredChain{
		gates:   NewChain(attributeWrite),
		level:   cluster.OpOpenExec.Tier(),
		permits: h.mayOpenExec,
	}

	mux.HandleFunc(
		"GET /tasks/{id}/exec",
		contentNegotiated(h.HandleTaskExec, feedHandlers{}, spa),
	)
	mux.Handle("POST /tasks/{id}/exec",
		openExec.ThenFunc(h.HandleCreateExecSession))
	mux.HandleFunc(
		"GET /exec",
		contentNegotiated(h.HandleListExecSessions, feedHandlers{}, spa),
	)
	mux.HandleFunc("GET /exec/{sid}", h.execSessionEntry(
		contentNegotiated(h.HandleGetExecSession, feedHandlers{}, spa),
	))
	mux.Handle("DELETE /exec/{sid}",
		execOp(cluster.OpEndExec, h.mayEndExec).AnswersNoContent().
			ThenFunc(h.HandleDeleteExecSession))
}

// stacks registers the stack routes.
func (rt routes) stacks() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	stackTier3 := h.tiered(pathResource("stack", "name"), config.OpsImpactful)

	// Stacks
	mux.HandleFunc(
		"GET /stacks",
		contentNegotiatedWithSSE(
			h.HandleListStacks,
			func(w http.ResponseWriter, r *http.Request) { h.streamList(w, r, cache.EventStack) },
			h.listFeeds("Stacks", cache.EventStack),
			spa,
		),
	)
	mux.HandleFunc(
		"GET /stacks/summary",
		contentNegotiated(h.HandleStackSummary, feedHandlers{}, spa),
	)
	stackFeeds := h.detailFeeds(cache.EventStack, "name", func(name string) string {
		return name
	})
	stackFeeds.yaml = h.HandleStackCompose
	mux.HandleFunc(
		"GET /stacks/{name}",
		contentNegotiatedWithSSE(h.HandleGetStack, func(w http.ResponseWriter, r *http.Request) {
			name := r.PathValue("name")
			stackMatch := sse.AnnotationsOn(
				h.cache, cache.EventStack, name, sse.StackMatcher(h.cache, name),
			)
			h.broadcaster.ServeSSE(w, r, h.aclMatchWrap(r, stackMatch), "")
		}, stackFeeds, spa),
	)
	mux.Handle("DELETE /stacks/{name}",
		stackTier3.Append(h.precond(h.stackRepresentation)).
			ThenFunc(h.HandleRemoveStack))
}

// configs registers the config routes.
func (rt routes) configs() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	cfgACL := h.writeResource("config")
	cfgTier2 := h.tiered(cfgACL, config.OpsConfiguration)
	cfgOp := h.operation(cfgACL)

	// Configs
	mux.HandleFunc(
		"GET /configs",
		contentNegotiatedWithSSE(
			h.HandleListConfigs,
			func(w http.ResponseWriter, r *http.Request) { h.streamList(w, r, cache.EventConfig) },
			h.listFeeds("Configs", cache.EventConfig),
			spa,
		),
	)
	mux.HandleFunc(
		"GET /configs/{id}",
		contentNegotiatedWithSSE(
			h.HandleGetConfig,
			func(w http.ResponseWriter, r *http.Request) {
				h.streamVersioned(w, r, cache.EventConfig, r.PathValue("id"))
			},
			h.detailFeeds(cache.EventConfig, "id", func(id string) string {
				if c, ok := h.cache.GetConfig(id); ok {
					return c.Spec.Name
				}
				return id
			}),
			spa,
		),
	)
	mux.Handle("DELETE /configs/{id}",
		cfgOp(cluster.OpRemoveConfig).Append(h.precond(h.configRepresentation)).AnswersNoContent().
			ThenFunc(h.HandleRemoveConfig))
	// The name is in the body, so the handler checks the write grant on it.
	mux.Handle("POST /configs", rt.createOp(cluster.OpCreateConfig).ThenFunc(h.HandleCreateConfig))
	mux.HandleFunc(
		"GET /configs/{id}/labels",
		contentNegotiated(h.HandleGetConfigLabels, feedHandlers{}, spa),
	)
	mux.Handle("PATCH /configs/{id}/labels",
		cfgTier2.Append(h.precond(h.configLabelsSpec().representation)).TakesJSONPatch().
			ThenFunc(h.HandlePatchConfigLabels))
}

// secrets registers the secret routes and secret entries.
func (rt routes) secrets() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	secACL := h.writeResource("secret")
	secTier2 := h.tiered(secACL, config.OpsConfiguration)
	secOp := h.operation(secACL)

	// Secrets
	mux.HandleFunc(
		"GET /secrets",
		contentNegotiatedWithSSE(
			h.HandleListSecrets,
			func(w http.ResponseWriter, r *http.Request) { h.streamList(w, r, cache.EventSecret) },
			h.listFeeds("Secrets", cache.EventSecret),
			spa,
		),
	)
	mux.HandleFunc(
		"GET /secrets/{id}",
		contentNegotiatedWithSSE(
			h.HandleGetSecret,
			func(w http.ResponseWriter, r *http.Request) {
				h.streamVersioned(w, r, cache.EventSecret, r.PathValue("id"))
			},
			h.detailFeeds(cache.EventSecret, "id", func(id string) string {
				if s, ok := h.cache.GetSecret(id); ok {
					return s.Spec.Name
				}
				return id
			}),
			spa,
		),
	)
	mux.Handle("DELETE /secrets/{id}",
		secOp(cluster.OpRemoveSecret).Append(h.precond(h.secretRepresentation)).AnswersNoContent().
			ThenFunc(h.HandleRemoveSecret))
	mux.Handle("POST /secrets", rt.createOp(cluster.OpCreateSecret).ThenFunc(h.HandleCreateSecret))
	mux.HandleFunc(
		"GET /secret-entries/{id}",
		contentNegotiated(h.HandleGetSecretEntry, feedHandlers{}, spa),
	)
	mux.HandleFunc(
		"GET /secrets/{id}/labels",
		contentNegotiated(h.HandleGetSecretLabels, feedHandlers{}, spa),
	)
	mux.Handle("PATCH /secrets/{id}/labels",
		secTier2.Append(h.precond(h.secretLabelsSpec().representation)).TakesJSONPatch().
			ThenFunc(h.HandlePatchSecretLabels))
}

// networks registers the network routes.
func (rt routes) networks() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	netOp := h.operation(h.writeResource("network"))

	// Networks
	mux.HandleFunc(
		"GET /networks",
		contentNegotiatedWithSSE(
			h.HandleListNetworks,
			func(w http.ResponseWriter, r *http.Request) { h.streamList(w, r, cache.EventNetwork) },
			h.listFeeds("Networks", cache.EventNetwork),
			spa,
		),
	)
	mux.HandleFunc(
		"GET /networks/{id}",
		contentNegotiatedWithSSE(
			h.HandleGetNetwork,
			func(w http.ResponseWriter, r *http.Request) {
				// Per-resource streams have no replay; see streamResource.
				id := r.PathValue("id")
				networkMatch := h.detailStreamMatch(
					cache.EventNetwork, id, sse.NetworkMatcher(h.cache, id),
				)
				h.broadcaster.ServeSSE(w, r, h.aclMatchWrap(r, networkMatch), "")
			},
			h.detailFeeds(cache.EventNetwork, "id", func(id string) string {
				if n, ok := h.cache.GetNetwork(id); ok {
					return n.Name
				}
				return id
			}),
			spa,
		),
	)
	mux.Handle(
		"DELETE /networks/{id}",
		netOp(
			cluster.OpRemoveNetwork,
		).Append(h.precond(h.networkRepresentation)).
			AnswersNoContent().
			ThenFunc(h.HandleRemoveNetwork),
	)
}

// volumes registers the volume routes.
func (rt routes) volumes() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA
	volOp := h.operation(pathResource("volume", "name"))

	// Volumes
	mux.HandleFunc(
		"GET /volumes",
		contentNegotiatedWithSSE(
			h.HandleListVolumes,
			func(w http.ResponseWriter, r *http.Request) { h.streamList(w, r, cache.EventVolume) },
			h.listFeeds("Volumes", cache.EventVolume),
			spa,
		),
	)
	mux.HandleFunc(
		"GET /volumes/{name}",
		contentNegotiatedWithSSE(
			h.HandleGetVolume,
			func(w http.ResponseWriter, r *http.Request) {
				h.streamResource(w, r, cache.EventVolume, r.PathValue("name"))
			},
			h.detailFeeds(cache.EventVolume, "name", func(name string) string {
				return name
			}),
			spa,
		),
	)
	mux.Handle("DELETE /volumes/{name}",
		volOp(cluster.OpRemoveVolume).Append(h.precond(h.volumeRepresentation)).AnswersNoContent().
			ThenFunc(h.HandleRemoveVolume))
}

// annotations registers the annotation routes. Their writes check the ACL in
// cluster.Annotations, against every resource the annotation names.
func (rt routes) annotations() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA

	mux.HandleFunc("GET /annotations", contentNegotiated(h.HandleAnnotations, feedHandlers{
		atom:        h.feedAnnotationsHandler(renderAtom),
		jsonFeed:    h.feedAnnotationsHandler(renderJSONFeed),
		csv:         true,
		csvParams:   annotationCSVParams,
		queryParams: annotationFeedParams,
	}, spa))
	mux.HandleFunc("GET /annotations/tags", contentNegotiated(h.HandleAnnotationTags, feedHandlers{
		csv:       true,
		csvParams: []string{"q", "limit", "offset"},
	}, spa))
	mux.Handle("POST /annotations",
		annotationWrite(h.mayAnnotate).AnswersWithABody().ThenFunc(h.HandleCreateAnnotation))
	mux.HandleFunc(
		"GET /annotations/{id}",
		contentNegotiated(h.HandleGetAnnotation, feedHandlers{}, spa),
	)
	mux.Handle(
		"PATCH /annotations/{id}",
		h.annotationEdit().TakesMergePatch().ThenFunc(h.HandlePatchAnnotation),
	)
	mux.Handle("DELETE /annotations/{id}",
		h.annotationEdit().AnswersNoContent().ThenFunc(h.HandleDeleteAnnotation))
}

// views registers the views across resources: ports, recommendations, history,
// search, the profile, and topology.
func (rt routes) views() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA

	// Published ports
	mux.HandleFunc("GET /ports", contentNegotiated(h.HandleListPorts, feedHandlers{csv: true}, spa))

	// Recommendations
	mux.HandleFunc(
		"GET /recommendations",
		contentNegotiated(h.HandleRecommendations, feedHandlers{
			atom:     h.feedRecommendationsHandler(renderAtom),
			jsonFeed: h.feedRecommendationsHandler(renderJSONFeed),
			csv:      true,
		}, spa),
	)

	// History
	mux.HandleFunc("GET /history", contentNegotiated(h.HandleHistory, feedHandlers{
		atom:        h.feedHistoryHandler(renderAtom),
		jsonFeed:    h.feedHistoryHandler(renderJSONFeed),
		csv:         true,
		csvParams:   historyCSVParams,
		queryParams: historyFeedParams,
	}, spa))

	// Search
	mux.HandleFunc("GET /search", contentNegotiated(h.HandleSearch, h.searchFeeds(), spa))

	// Profile
	mux.HandleFunc("GET "+profilePath, contentNegotiated(h.HandleProfile, feedHandlers{}, spa))

	// Topology
	mux.HandleFunc("GET /topology", func(w http.ResponseWriter, r *http.Request) {
		r, ct := choose(
			r,
			topologySends,
			ContentTypeHTML, ContentTypeJGF, ContentTypeJSON, ContentTypeGraphML, ContentTypeDOT,
		)

		switch ct {
		case ContentTypeHTML:
			spa.ServeHTTP(w, r)
		case ContentTypeJGF, ContentTypeJSON:
			allowReads(w)
			h.HandleTopology(w, r)
		case ContentTypeGraphML:
			allowReads(w)
			h.HandleTopologyGraphML(w, r)
		case ContentTypeDOT:
			allowReads(w)
			h.HandleTopologyDOT(w, r)
		default:
			notAcceptable(
				w,
				r,
				"text/html, application/vnd.jgf+json, application/json, application/graphml+xml, text/vnd.graphviz",
			)
		}
	})

	// The two projections removed in 0.13.0 need explicit routes: neither path
	// carries a mid-path extension, so the SPA catch-all on "/" would answer a
	// JSON client 200 with a dashboard. 410 rather than 404: gone for good.
	for _, removed := range []string{"/topology/networks", "/topology/placement"} {
		mux.HandleFunc("GET "+removed, func(w http.ResponseWriter, r *http.Request) {
			problem.Write(
				w,
				r,
				"API012",
				"this projection was removed; GET /topology serves the whole graph, "+
					"and both views are derived from it",
			)
		})
	}
}

// mounts registers what other packages serve under this mux, opt-in profiling, and the entry point.
func (rt routes) mounts() {
	mux, spa := rt.mux, rt.cfg.SPA
	cfg := rt.cfg

	// Profiling (opt-in via CETACEAN_PPROF=true)
	if cfg.EnablePprof {
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	}

	// MCP server (mounted before SPA fallback so /mcp doesn't fall through).
	if cfg.MCPHandler != nil {
		mux.Handle("/mcp", cfg.MCPHandler)
	}

	// OAuth 2.1 authorization server endpoints. Wired by main.go when
	// oauth.enabled is set; the api package itself doesn't reach into
	// internal/oauth.
	if cfg.OAuthRoutes != nil {
		cfg.OAuthRoutes(mux.mux, "")
	}

	// The web API's entry point. /{$} matches "/" alone, so the catch-all
	// below still answers every other unmatched path, and text/html still
	// reaches the dashboard — which is what a browser at the origin wants.
	mux.HandleFunc("GET /{$}", contentNegotiated(HandleEntrypoint, feedHandlers{}, spa))

	// The same resource under the name static hosting taught clients to
	// expect; negotiate has stripped any suffix, so one route covers all three
	// spellings. Served rather than redirected: the root has no spelling that
	// carries a suffix, and "/.html" is a path proxies are hardened to refuse.
	mux.HandleFunc("GET /index", contentNegotiated(HandleEntrypoint, feedHandlers{}, spa))
}

// fallback registers the catch-all that serves the dashboard, which must be registered last.
func (rt routes) fallback() {
	h, mux, spa := rt.h, rt.mux, rt.cfg.SPA

	// SPA fallback (must be last). It answers 404 and never 406: a file it has
	// is one representation with nothing to negotiate, and a path it does not
	// have is no resource to hold representations at all.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// A known suffix in an inner segment (/nodes.atom/feed) is a feed
		// reader's probe, not a client-side route. Decided here because only
		// this route knows nothing matched: `spa` is also the text/html arm of
		// every contentNegotiated endpoint, where web.json is a real resource.
		if hasMidPathExtension(r.URL.Path) {
			problem.WriteStatus(w, r, http.StatusNotFound, "no such resource")
			return
		}

		// The SPA has no route under /-/ and answers only GET and HEAD, so a
		// method some route serves at this path is a wrong one, not the
		// dashboard; under /-/, or for a client that rules out HTML, so is a read.
		meta := strings.HasPrefix(r.URL.Path, "/-/")
		if meta || !isSafeMethod(r.Method) || htmlUnacceptable(r.Context()) {
			if len(mux.allows(r)) > 0 {
				allow, patch := mux.open(r, h.levelFor(r))
				w.Header().Set("Allow", strings.Join(allow, ", "))
				varyByIdentity(w)
				if r.Method == http.MethodOptions {
					if patch != "" {
						w.Header().Set("Accept-Patch", patch)
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				problem.WriteStatus(
					w,
					r,
					http.StatusMethodNotAllowed,
					r.Method+" is not allowed here",
				)
				return
			}
		}
		if meta {
			problem.WriteStatus(w, r, http.StatusNotFound, "no such resource")
			return
		}

		spa.ServeHTTP(w, r)
	})
}

func requireReady(h *Handlers, mux *routeRecorder) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A loaded snapshot is served to every representation of a read
			// alike. Without one, the dashboard renders its own error, a stream
			// says so by closing, and a type nothing serves is the endpoint's
			// 406. A write still needs Docker itself, snapshot or not.
			ct := ContentTypeFromContext(r.Context())
			servedFromSnapshot := isSafeMethod(r.Method) && h.cache.Populated()
			if !h.isReady() && !servedFromSnapshot && readsClusterState(mux, r) &&
				ct != ContentTypeHTML && ct != ContentTypeSSE &&
				ct != ContentTypeUnsupported {
				problem.Write(w, r, "ENG001", "Docker daemon is not reachable")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// isSafeMethod reports whether r.Method only reads, never mutates Docker.
func isSafeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// readsClusterState reports whether the endpoint answering this request reads
// the cache. The mux is asked, as unrouted paths fall to the SPA's embedded
// files. The authorization server counts as not reading it: a token is how a
// client reaches the deployment it is trying to diagnose.
func readsClusterState(mux *routeRecorder, r *http.Request) bool {
	path := r.URL.Path

	switch pattern := mux.route(r); {
	case pattern == "" || pattern == "/":
		return false
	case strings.HasPrefix(path, "/-/"),
		strings.HasPrefix(path, "/api"),
		strings.HasPrefix(path, "/auth/"),
		strings.HasPrefix(path, "/oauth/"),
		strings.HasPrefix(path, "/.well-known/"),
		path == "/",
		path == "/index",
		path == openSearchPath,
		path == profilePath,
		// The metrics proxy asks Prometheus, which is how an outage is diagnosed.
		path == "/metrics",
		strings.HasPrefix(path, "/metrics/labels"):
		return false
	default:
		return true
	}
}

func securityHeaders(tlsEnabled bool, inlineScriptHashes []string) Constructor {
	// Built once: the policy is the same on every response, and hashing the
	// SPA's inline scripts per request would be pure waste.
	csp := contentSecurityPolicy(inlineScriptHashes)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Security-Policy", csp)
			if tlsEnabled {
				w.Header().Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// writeIdentityJSONLD writes an auth identity as a JSON-LD DetailResponse.
// Used by the /auth/whoami handler.
func writeIdentityJSONLD(w http.ResponseWriter, r *http.Request, id *auth.Identity) {
	if !acceptable(r, ContentTypeJSON) {
		notAcceptable(w, r, "application/json")
		return
	}

	allowReads(w)
	writeJSON(w, NewDetailResponse(r.Context(), "/auth/whoami", "Identity", id))
}
