package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/docker/docker/api/types/swarm"
	oteltrace "go.opentelemetry.io/otel/trace"
	"tailscale.com/tsnet"

	"github.com/radiergummi/cetacean/internal/acl"
	"github.com/radiergummi/cetacean/internal/api"
	"github.com/radiergummi/cetacean/internal/api/reqctx"
	"github.com/radiergummi/cetacean/internal/api/sse"
	"github.com/radiergummi/cetacean/internal/attestations"
	"github.com/radiergummi/cetacean/internal/audit"
	"github.com/radiergummi/cetacean/internal/auth"
	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/cluster"
	"github.com/radiergummi/cetacean/internal/config"
	"github.com/radiergummi/cetacean/internal/core"
	"github.com/radiergummi/cetacean/internal/docker"
	"github.com/radiergummi/cetacean/internal/exec"
	"github.com/radiergummi/cetacean/internal/imagecheck"
	"github.com/radiergummi/cetacean/internal/mcp"
	"github.com/radiergummi/cetacean/internal/mcp/tracing"
	"github.com/radiergummi/cetacean/internal/metrics"
	"github.com/radiergummi/cetacean/internal/oauth"
	promapi "github.com/radiergummi/cetacean/internal/prometheus"
	"github.com/radiergummi/cetacean/internal/recommendations"
	"github.com/radiergummi/cetacean/internal/timeline"
	"github.com/radiergummi/cetacean/internal/version"
)

//go:embed frontend/dist/*
var frontendDist embed.FS

// widgetDist holds the MCP Apps widget bundles, one self-contained HTML
// document per widget, built by `npm run build:widgets`. Like frontend/dist
// above, it must exist before `go build`.
//
//go:embed frontend/dist-widgets/*
var widgetDist embed.FS

//go:embed api/openapi.yaml
var openapiSpec []byte

//go:embed api/asyncapi.yaml
var asyncapiSpec []byte

// scalarJS is the Scalar API reference bundle served at /api/scalar.js, copied
// out of node_modules by the frontend build's postbuild step, so Dependabot,
// the SBOM and THIRD_PARTY_LICENSES govern it. A missing file fails the build.
//
//go:embed frontend/dist/scalar.js
var scalarJS []byte

func main() {
	flags, err := config.ParseFlags(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(0)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "flag error: %v\n", err)
		os.Exit(2)
	}

	switch {
	case len(flags.Args) == 0:
	case len(flags.Args) == 1 && flags.Args[0] == "healthcheck":
		os.Exit(runHealthcheck(flags))
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", strings.Join(flags.Args, " "))
		os.Exit(2)
	}

	if flags.Version {
		fmt.Printf(
			"cetacean %s (commit %s, built %s)\n",
			version.Version,
			version.Commit,
			version.Date,
		)
		os.Exit(0)
	}

	s, err := loadSettings(flags)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}

	var logHandler slog.Handler
	opts := &slog.HandlerOptions{Level: s.cfg.SlogLevel()}
	if s.cfg.LogFormat == "text" {
		logHandler = slog.NewTextHandler(os.Stdout, opts)
	} else {
		logHandler = slog.NewJSONHandler(os.Stdout, opts)
	}
	slog.SetDefault(slog.New(reqctx.LogHandler(logHandler)))

	if s.configPath != "" {
		slog.Info("loaded config file", "path", s.configPath, "discovered", flags.Config == "")
	}

	if err := run(s); err != nil {
		slog.Error("cetacean stopped", "error", err)
		os.Exit(1)
	}
}

// settings is the configuration startup loads and refuses before logging is
// set up, so a misconfiguration reaches the terminal as one plain line.
type settings struct {
	cfg        *config.Config
	authCfg    *config.AuthConfig
	tlsCfg     config.TLSConfig
	aclCfg     config.ACLConfig
	sizing     *config.SizingConfig
	configPath string
}

func loadSettings(flags *config.Flags) (settings, error) {
	if err := config.CheckEnv(os.Environ()); err != nil {
		return settings{}, fmt.Errorf("configuration error: %w", err)
	}

	cfg, fc, configPath, err := config.LoadFlagged(flags)
	if err != nil {
		return settings{}, fmt.Errorf("configuration error: %w", err)
	}

	authCfg, err := config.LoadAuth(flags, fc, cfg.PublicURL, cfg.BasePath)
	if err != nil {
		return settings{}, fmt.Errorf("auth configuration error: %w", err)
	}

	tlsCfg := config.LoadTLS(flags, fc)
	if err := config.Validate(cfg, *authCfg, tlsCfg); err != nil {
		return settings{}, err
	}

	if authCfg.Mode == "headers" {
		// realIP reads the one, the provider the other; they must agree.
		authCfg.Headers.TrustedProxies = cfg.TrustedProxies
	}

	aclCfg, err := config.LoadACL(fc)
	if err != nil {
		return settings{}, err
	}

	var sizing *config.SizingConfig
	if cfg.Recommendations {
		if sizing, err = config.LoadSizing(fc); err != nil {
			return settings{}, fmt.Errorf("failed to load sizing config: %w", err)
		}
	}

	return settings{
		cfg:        cfg,
		authCfg:    authCfg,
		tlsCfg:     tlsCfg,
		aclCfg:     aclCfg,
		sizing:     sizing,
		configPath: configPath,
	}, nil
}

// run serves until a signal, returning rather than exiting so every deferred
// close, the tracing flush among them, runs on the way out.
func run(s settings) error {
	cfg, authCfg, tlsCfg := s.cfg, s.authCfg, s.tlsCfg
	tsnetMode := authCfg.Mode == "tailscale" && authCfg.Tailscale.Mode == "tsnet"

	// Resolved before either setup so both read the same value. config.Validate
	// has already refused an unreachable one for the authorization server; MCP
	// alone only wants it for its tool icon URLs.
	issuer, reachable := cfg.OAuthIssuer(tlsCfg.Enabled())
	if !reachable && cfg.MCP.Enabled {
		slog.Warn(
			"no reachable issuer could be derived from server.listen_addr; MCP tool icons will point at an unreachable URL. Set server.public_url to the URL clients reach from outside.",
			"derived_issuer",
			issuer,
			"listen_addr",
			cfg.ListenAddr,
		)
	}

	var err error
	var authProvider auth.Provider
	var tsnetServer *tsnet.Server
	var tsnetLn net.Listener
	switch authCfg.Mode {
	case "none":
		authProvider = &auth.NoneProvider{}
	case "oidc":
		authProvider, err = auth.NewOIDCProvider(context.Background(), auth.OIDCProviderConfig{
			Issuer:       authCfg.OIDC.Issuer,
			ClientID:     authCfg.OIDC.ClientID,
			ClientSecret: authCfg.OIDC.ClientSecret,
			RedirectURL:  authCfg.OIDC.RedirectURL,
			Scopes:       authCfg.OIDC.Scopes,
			SessionKey:   authCfg.OIDC.SessionKey,
			BasePath:     cfg.BasePath,
		})
		if err != nil {
			return fmt.Errorf("OIDC provider setup failed: %w", err)
		}
	case "tailscale":
		if tsnetMode {
			authProvider, tsnetServer, tsnetLn, err = auth.NewTailscaleTsnetProvider(
				authCfg.Tailscale.Hostname,
				authCfg.Tailscale.AuthKey,
				authCfg.Tailscale.StateDir,
				authCfg.Tailscale.Capability,
			)
			if err != nil {
				return fmt.Errorf("tsnet setup failed: %w", err)
			}
			defer tsnetServer.Close()
			defer tsnetLn.Close()
		} else {
			authProvider = auth.NewTailscaleLocalProvider(authCfg.Tailscale.Capability)
		}
	case "cert":
		authProvider = &auth.CertProvider{}
	case "headers":
		var extraHeaders []string
		if s.aclCfg.HeadersACL != "" {
			extraHeaders = append(extraHeaders, s.aclCfg.HeadersACL)
		}
		authProvider = auth.NewHeadersProvider(authCfg.Headers, extraHeaders...)
	default:
		return fmt.Errorf("unknown auth mode %q", authCfg.Mode)
	}

	// State cache — created first so its history can be passed to the broadcaster
	stateCache := cache.New(nil, cache.WithHistorySize(cfg.HistoryEntries))

	// SSE broadcaster — needs history for Last-Event-ID replay
	broadcaster := sse.NewBroadcaster(cfg.SSEBatchInterval, stateCache.History())
	defer broadcaster.Close()

	// The metrics stream, log follows and MCP listens end with it at shutdown,
	// as broadcaster.Close ends the event streams.
	streams := sse.NewLifetime()

	closeStreams := func() {
		broadcaster.Close()
		streams.End()
	}

	// Wire cache changes to SSE broadcaster.
	// The cancel function is intentionally dropped: the broadcaster and cache
	// share the process lifetime, so there is no window in which detaching the
	// listener would matter.
	stateCache.AddOnChangeListener(func(e cache.Event) {
		broadcaster.Broadcast(e)
	})

	// Docker client + watcher
	dockerClient, err := docker.NewClient(cfg.DockerHost, docker.TLS{
		CA:   cfg.DockerTLS.CA,
		Cert: cfg.DockerTLS.Cert,
		Key:  cfg.DockerTLS.Key,
	})
	if err != nil {
		return fmt.Errorf("docker client failed: %w", err)
	}
	defer dockerClient.Close() //nolint:errcheck // best-effort shutdown close

	dockerClient.AttributeTo(stateCache.Attributions())

	// A too-old daemon refuses every request, which otherwise surfaces as
	// empty listings and a failing readiness probe.
	versionCtx, versionCancel := context.WithTimeout(context.Background(), dockerProbeTimeout)
	err = dockerClient.CheckAPIVersion(versionCtx)

	versionCancel()

	if err != nil {
		return fmt.Errorf("unsupported Docker Engine at %s: %w", cfg.DockerHost, err)
	}

	// Created once, for whichever feature needs it: the cache snapshot, the
	// timeline, the authorization server's token store. None is tied to another,
	// so any reason alone is enough, and one call means one place that can fail.
	dataDirReady := false
	if cfg.Snapshot || cfg.Timeline || cfg.OAuth.Enabled {
		//nolint:gosec // DataDir is operator-configured, not user input
		if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
			slog.Warn(
				"could not create data dir; snapshots, history and OAuth state will not persist",
				"error", err,
				"path", cfg.DataDir,
			)
		} else {
			dataDirReady = true
		}
	}

	var clusterDir string
	if dataDirReady && (cfg.Snapshot || cfg.Timeline) {
		clusterDir, err = swarmStorage(context.Background(), cfg.DataDir, dockerClient.SwarmInspect)
		if err != nil {
			slog.Warn(
				"running without snapshot or timeline persistence until restart",
				"error",
				err,
			)
		}
	}
	snapshotPath := ""
	if cfg.Snapshot && clusterDir != "" {
		snapshotPath = filepath.Join(clusterDir, "snapshot.json")
		if err := stateCache.LoadFromDisk(snapshotPath); err != nil {
			slog.Info("no snapshot loaded", "error", err)
		} else {
			slog.Info("loaded snapshot from disk", "age", stateCache.SnapshotAge())
		}
	}

	// Before the watcher starts; see History.Restore.
	var (
		timelineStore  timeline.Store
		timelineWriter *timeline.Writer
	)
	if cfg.Timeline && clusterDir != "" {
		timelineStore = restoreTimeline(
			filepath.Join(clusterDir, "cetacean.db"),
			stateCache,
			cfg.HistoryEntries,
		)
	}
	if timelineStore != nil {
		// Taken before the first sync, which forgets the services removed in the
		// gap, and retaken at each gap for the next.
		serviceStacks := stateCache.ServiceStacks()

		timelineWriter = timeline.NewWriter(
			timelineStore,
			stateCache.History(),
			cfg.HistoryEntries,
			func(ctx context.Context, from, streamSince time.Time) {
				var recovered cache.Recovery
				if !streamSince.IsZero() {
					recovered = docker.RecoverGap(
						ctx,
						dockerClient,
						from,
						streamSince,
						serviceStacks,
					)
				}

				stateCache.RecordRecoveredGap(from, recovered)
				serviceStacks = stateCache.ServiceStacks()
			},
		)
	}

	watcher := docker.NewWatcher(dockerClient, stateCache, snapshotPath)
	watcher.SetTaskPollInterval(cfg.DockerTaskPollInterval)

	// Start watcher in background
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Waited for at shutdown, within the same grace as the server, so the
	// watcher's last snapshot lands before the Docker client closes.
	watcherStopped := make(chan struct{})
	// The gap is recorded before the stream records anything, and coverage
	// opens only after it; a lost stream, or a shutdown, ends the heartbeats.
	watching := make(chan struct{})
	var watchingOnce sync.Once
	watcher.SetOnWatching(func(streamSince time.Time) {
		defer watchingOnce.Do(func() { close(watching) })

		if timelineWriter != nil {
			timelineWriter.RecordGap(ctx, streamSince)
		}
	})

	if timelineWriter != nil {
		timelineWriter.SetLive(func() bool { return ctx.Err() == nil && watcher.Watching() })
	}

	go func() {
		defer close(watcherStopped)
		watcher.Run(ctx)
	}()

	// Stopped only after the watcher and the HTTP server, so the changes and
	// annotations they recorded last are written; a nil store stops at once.
	timelineCtx, stopTimeline := context.WithCancel(context.Background())
	timelineStopped := make(chan struct{})
	go func() {
		defer close(timelineStopped)

		if timelineWriter != nil {
			timelineWriter.Run(timelineCtx, watching)
		}
	}()

	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)

		<-ctx.Done()
		grace, cancelGrace := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancelGrace()

		select {
		case <-watcherStopped:
		case <-grace.Done():
			slog.Warn(
				"the watcher did not stop within the shutdown grace; its snapshot may be stale",
			)
		}
	}()

	// stopRecording runs once the HTTP server has stopped, or never started.
	stopRecording := sync.OnceFunc(func() {
		stop()
		<-watcherDone

		// A window of its own: a watcher that used up the grace would otherwise
		// leave no time to write what it recorded last.
		stopTimeline()
		select {
		case <-timelineStopped:
			if timelineStore != nil {
				if err := timelineStore.Close(); err != nil {
					slog.Warn("could not close the timeline", "error", err)
				}
			}
		case <-time.After(timelineGrace):
			slog.Warn("the change history was not written within its shutdown grace")
		}
	})

	// Every return from here on, an early error included, stops the watcher
	// and waits for the history's last write.
	defer stopRecording()

	// API — pass ready channel so /-/ready reports sync status
	var promClient *promapi.Client
	var metricsProxy *promapi.Proxy
	if cfg.PrometheusURL != "" {
		promClient = promapi.NewClient(cfg.PrometheusURL)
		metricsProxy = promapi.NewProxy(cfg.PrometheusURL)
		slog.Info("prometheus configured", "url", cfg.PrometheusURL)
	} else {
		slog.Warn("prometheus not configured, metrics disabled")
	}
	imageChecker := startImageCheck(ctx, cfg, stateCache.ListServices, watcher.Ready())
	imageAttestations := startImageAttestations(cfg)

	// Recommendations engine
	var recEngine *recommendations.Engine
	if cfg.Recommendations {
		sizingCfg := s.sizing

		var checkers []recommendations.Checker
		// Always register cache-only checkers. The operational checker derives
		// flaky-service detection from the cache and falls back gracefully when
		// Prometheus is unavailable (node disk/memory checks are skipped).
		var opQuery recommendations.QueryFunc
		if promClient != nil {
			opQuery = promClient.InstantQuery
		}
		checkers = append(checkers,
			recommendations.NewConfigChecker(stateCache),
			recommendations.NewClusterChecker(stateCache),
			recommendations.NewOperationalChecker(opQuery, stateCache, sizingCfg.Lookback),
		)
		if imageChecker != nil {
			checkers = append(checkers, recommendations.NewImageChecker(
				stateCache,
				func(svc swarm.Service) (string, bool) {
					update := cluster.ServiceImageUpdate(svc, imageChecker)
					if update == nil {
						return "", false
					}

					return update.Image, true
				},
			))
		}
		// Register Prometheus-dependent checkers when available.
		if promClient != nil {
			checkers = append(
				checkers,
				recommendations.NewSizingChecker(promClient.InstantQuery, stateCache, sizingCfg),
			)
		}
		recEngine = recommendations.NewEngine(checkers...)
		if recEngine != nil {
			go recEngine.RunAfter(ctx, watcher.Ready())
			slog.Info("recommendation engine started", "checkers", len(checkers))
		}
	} else {
		slog.Info("recommendation engine disabled")
	}

	aclEval, stopPolicyWatch, err := acl.FromConfig(authCfg.Mode, s.aclCfg, stateCache)
	if err != nil {
		return err
	}
	defer stopPolicyWatch()

	slog.Info("operations level", "level", cfg.OperationsLevel)
	if authCfg.Mode == "none" && cfg.OperationsLevel > config.OpsReadOnly {
		slog.Warn(
			"auth.mode is none with writes enabled: anyone who can reach the server may "+
				"change the cluster up to the operations level",
			"operations_level", cfg.OperationsLevel,
		)
	}
	if authCfg.Mode == "none" && stateCache.AnnotationsOn() {
		slog.Warn("auth.mode is none: anyone who can reach the server may write annotations, " +
			"at every operations level including 0")
	}
	if cfg.Exec.Enabled && cfg.OperationsLevel < cluster.OpOpenExec.Tier() {
		slog.Warn("exec.enabled has no effect below server.operations_level 3")
	}
	shared := core.New(stateCache, streams)
	handlers := api.NewHandlers(
		shared,
		broadcaster,
		dockerClient,
		dockerClient,
		dockerClient,
		dockerClient,
		watcher.Ready(),
		promClient,
		cfg.OperationsLevel,
		recEngine,
		aclEval,
	)

	handlers.SetTokenOperationsLevel(
		cfg.OAuth.EffectiveTokenOperationsLevel(cfg.OperationsLevel),
	)

	if imageChecker != nil {
		handlers.SetImageDigests(imageChecker)
	}

	if imageAttestations != nil {
		handlers.SetAttestations(imageAttestations)
	}

	if cfg.Exec.Enabled {
		closeExec, err := startExec(ctx, cfg, handlers, dockerClient, aclEval)
		if err != nil {
			return err
		}
		// Stopped first on an early return too, or the wait would never end.
		defer func() { stop(); closeExec() }()
	}

	// SPA
	distFS, err := fs.Sub(frontendDist, "frontend/dist")
	if err != nil {
		return fmt.Errorf("failed to create sub FS: %w", err)
	}
	spa := api.NewSPAHandler(distFS, cfg.BasePath)

	// The SPA applies the stored theme from an inline script before the first
	// paint; the CSP allows it by hashing the document actually being served,
	// so the policy cannot drift from an edit to index.html.
	inlineScriptHashes, err := api.InlineScriptHashes(distFS)
	if err != nil {
		return fmt.Errorf("failed to hash the SPA's inline scripts: %w", err)
	}

	if cfg.Pprof {
		slog.Warn("pprof endpoints enabled", "path", "/debug/pprof/")
	}

	var corsConfig *api.CORSConfig
	if len(cfg.CORSOrigins) > 0 {
		corsConfig = &api.CORSConfig{AllowedOrigins: cfg.CORSOrigins}
		slog.Info("CORS enabled", "origins", cfg.CORSOrigins)

		// A wildcard can only answer half of what this setting decides: "*" is
		// not an origin, so it cannot be trusted for cross-origin writes.
		if corsConfig.Wildcard() {
			slog.Warn(
				"server.cors.origins is a wildcard: browsers may read the API " +
					"from any origin, but cross-origin writes are refused. List " +
					"the origins explicitly to allow them.",
			)
		}
	}

	// Opt-in: with no collector configured the MCP server keeps mcp-go's noop
	// tracer. The MCP server is the only thing emitting spans, so building the
	// pipeline without it would leave a batch processor and its goroutine
	// alive for the life of the process with nothing able to feed them.
	var mcpTracer oteltrace.Tracer

	if cfg.OTelEndpoint != "" && !cfg.MCP.Enabled {
		slog.Warn(
			"tracing is configured but the MCP server is disabled, so no spans will be exported",
			"endpoint", cfg.OTelEndpoint,
		)
	}

	if cfg.OTelEndpoint != "" && cfg.MCP.Enabled {
		traceProvider, err := tracing.NewProvider(ctx, cfg.OTelEndpoint, version.Version)
		if err != nil {
			return fmt.Errorf("tracing setup failed: %w", err)
		}

		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			if err := traceProvider.Shutdown(shutdownCtx); err != nil {
				slog.Warn("tracing shutdown failed", "error", err)
			}
		}()

		mcpTracer = traceProvider.Tracer()
		slog.Info("distributed tracing enabled", "endpoint", cfg.OTelEndpoint)
	}

	if mcpInClear(cfg.MCP.Enabled, authCfg.Mode, tlsCfg.Enabled() || tsnetMode, cfg.PublicURL) {
		slog.Warn("MCP is enabled without TLS: credentials reach /mcp in clear text. " +
			"Set tls.cert and tls.key, or server.public_url to the https URL of a terminating proxy.")
	}

	var tsnetDomains []string
	if tsnetServer != nil {
		tsnetDomains = tsnetServer.CertDomains()
	}

	if warning := hostGuardWarning(
		cfg.ListenAddr, cfg.PublicURL, cfg.AllowedHosts, tsnetDomains,
	); warning != "" {
		slog.Warn(warning)
	}

	// One set for both guards, so /mcp never answers a Host the API refuses.
	hosts := auth.NewHostSet(
		cfg.PublicURL,
		append(allowedHosts(cfg.ListenAddr, tsnetDomains), cfg.AllowedHosts...)...,
	)

	deps := mcpDeps{
		cfg:          cfg,
		hosts:        hosts,
		cors:         corsConfig,
		authMode:     authCfg.Mode,
		authProvider: authProvider,
		issuer:       issuer,
		dataDirReady: dataDirReady,
		shared:       shared,
		writeClient:  dockerClient,
		logs:         dockerClient,
		acl:          aclEval,
		rec:          recEngine,
		prometheus:   promClient,
		images:       imageChecker,
		attestations: imageAttestations,
		tracer:       mcpTracer,
	}

	oauthSrv := setupOAuth(deps)

	// One nil check for both consumers. A nil *oauth.Server is not a nil
	// interface and not a nil func value, so assigning it unguarded would arm
	// bearerAuth on a nil receiver and mount routes that call through nothing.
	var (
		tokenVerifier mcp.TokenVerifier
		oauthRoutes   func(mux *http.ServeMux, basePath string)
		apiTokens     auth.APITokens
		tokenRevoker  api.TokenRevoker
		mcpResource   string
	)
	if oauthSrv != nil {
		tokenVerifier, oauthRoutes, tokenRevoker = oauthSrv, oauthSrv.RegisterRoutes, oauthSrv
		mcpResource = oauthSrv.ResourceIdentifier(mcp.MountPath)

		// Only when the API is actually offered as a resource: without it there
		// is no audience a token could carry, so a verifier here would refuse
		// every bearer it was handed instead of leaving it to the provider.
		if cfg.OAuth.APITokens {
			apiTokens = auth.APITokens{
				Verifier: oauthSrv,
				Resource: oauthSrv.ResourceIdentifier(""),
			}
		}
	}

	mcpHandler, closeMCP, err := setupMCP(deps, tokenVerifier, mcpResource)
	if err != nil {
		return err
	}
	defer closeMCP()

	router := api.NewRouter(api.RouterConfig{
		Handlers:           handlers,
		Broadcaster:        broadcaster,
		MetricsProxy:       metricsProxy,
		SPA:                spa,
		InlineScriptHashes: inlineScriptHashes,
		OpenAPISpec:        openapiSpec,
		AsyncAPISpec:       asyncapiSpec,
		ScalarJS:           scalarJS,
		EnablePprof:        cfg.Pprof,
		EnableSelfMetrics:  cfg.SelfMetrics,
		EnableVersionCheck: cfg.VersionCheck,
		AuthProvider:       authProvider,
		BasePath:           cfg.BasePath,
		PublicURL:          cfg.PublicURL,
		Hosts:              hosts,
		CORS:               corsConfig,
		TLSEnabled:         tlsCfg.Enabled() || tsnetMode,
		TrustedProxies:     cfg.TrustedProxies,
		ForwardedHeaders:   cfg.ForwardedHeaders,
		Resyncer:           watcher,
		Liveness:           watcher,
		Refresher:          watcher,
		MCPHandler:         mcpHandler,
		OAuthRoutes:        oauthRoutes,
		APITokens:          apiTokens,
		TokenRevoker:       tokenRevoker,
	})

	var serverTLSConfig *tls.Config
	// Only where we terminate TLS ourselves: behind a TLS-terminating proxy
	// the client certificate arrives in a header the proxy already verified,
	// and this config would never be consulted.
	if authCfg.Mode == "cert" && tlsCfg.Enabled() {
		//nolint:gosec // G703: the CA path is operator-configured, not user input
		caCert, err := os.ReadFile(filepath.Clean(authCfg.Cert.CA))
		if err != nil {
			return fmt.Errorf("failed to read CA cert: %w", err)
		}
		caPool := x509.NewCertPool()
		if !caPool.AppendCertsFromPEM(caCert) {
			return errors.New("failed to parse CA cert")
		}
		serverTLSConfig = clientCertTLS(caPool)
	}

	// tsnet mode: dual listeners (tailnet for app, regular for meta only)
	if tsnetLn != nil {
		// The watcher stops when ctx does, which a failed listener does not cause:
		// waiting on it then would hold the process until a signal.
		if err := serveDualListeners(
			ctx,
			cfg,
			router,
			handlers,
			tsnetLn,
			closeStreams,
		); err != nil {
			return err
		}

		stopRecording()
		slog.Info("shutdown complete")

		return nil
	}

	server := &http.Server{
		Addr:         cfg.ListenAddr,
		Handler:      router,
		ReadTimeout:  serverReadTimeout,
		WriteTimeout: 0, // SSE requires no write timeout; per-request timeouts used instead
		IdleTimeout:  serverIdleTimeout,
		TLSConfig:    serverTLSConfig,
	}

	// Shutdown waits for every handler to return, and a stream never does on
	// its own: end them first, or each deploy waits out the grace.
	server.RegisterOnShutdown(closeStreams)

	// Graceful shutdown. ListenAndServe returns ErrServerClosed as soon as
	// Shutdown closes the listeners, so main waits on drained rather than
	// returning mid-drain.
	drained := make(chan struct{})

	go func() {
		defer close(drained)

		<-ctx.Done()
		slog.Info("shutting down", "cause", context.Cause(ctx))
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer shutdownCancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			slog.Error("shutdown error", "error", err)
		}
	}()

	slog.Info(
		"server started",
		"listen_addr",
		cfg.ListenAddr,
		"base_path",
		cfg.BasePath,
		"version",
		version.Version,
		"commit",
		version.Commit,
		"auth",
		authCfg.Mode,
	)
	if tlsCfg.Enabled() {
		slog.Info("TLS enabled", "cert", tlsCfg.Cert, "key", tlsCfg.Key)
		if err := server.ListenAndServeTLS(tlsCfg.Cert, tlsCfg.Key); err != http.ErrServerClosed {
			return fmt.Errorf("server error: %w", err)
		}
	} else {
		if err := server.ListenAndServe(); err != http.ErrServerClosed {
			return fmt.Errorf("server error: %w", err)
		}
	}

	<-drained
	stopRecording()
	slog.Info("shutdown complete")

	return nil
}

// openTimeline opens the timeline, waiting up to timelineHeldWait while
// another process holds it.
func openTimeline(ctx context.Context, path string) (*timeline.SQLite, error) {
	deadline := time.Now().Add(timelineHeldWait)

	for waited := false; ; waited = true {
		store, err := timeline.OpenSQLite(ctx, path)
		if !errors.Is(err, timeline.ErrHeld) || time.Now().After(deadline) {
			return store, err
		}

		if !waited {
			slog.InfoContext(ctx, "the timeline is held by another process; waiting", "path", path)
		}

		time.Sleep(time.Second)
	}
}

// restoreTimeline opens the timeline and fills the history and the annotations
// from it, or returns nil when it cannot: the history then lives in memory
// only, as it would with storage.timeline off, and startup goes on.
func restoreTimeline(path string, stateCache *cache.Cache, keep int) timeline.Store {
	ctx := context.Background()

	store, err := openTimeline(ctx, path)
	if err != nil {
		slog.Warn("could not open the timeline; the change history will not persist",
			"error", err, "path", path)
		return nil
	}

	entries, last, err := store.Restore(ctx, keep)
	if err != nil {
		_ = store.Close()
		slog.Warn("could not restore the timeline; the change history will not persist",
			"error", err, "path", path)
		return nil
	}

	annotations, err := store.Annotations(ctx)
	if err != nil {
		_ = store.Close()
		slog.Warn("could not restore the annotations; the change history will not persist",
			"error", err, "path", path)
		return nil
	}

	stateCache.History().Restore(entries, last, store.Instance())

	// IDs past Count reach readers before the first flush stores any of them;
	// storing Count now makes the next start skip them even after a crash.
	if err := store.Commit(ctx, timeline.Batch{Last: stateCache.History().Count()}); err != nil {
		slog.Warn("could not reserve history IDs; a crash before the first write may reissue them",
			"error", err, "path", path)
	}

	stateCache.RestoreAnnotations(store, annotations)
	slog.Info("restored the change history",
		"entries", len(entries), "annotations", len(annotations))

	return store
}

// dockerProbeTimeout bounds the startup version probe, so a socket that
// accepts and then says nothing cannot hold startup open.
const dockerProbeTimeout = 10 * time.Second

// Every listener shares these; none sets a write timeout, since SSE streams
// for as long as the client stays.
const (
	serverReadTimeout = 5 * time.Second
	serverIdleTimeout = 120 * time.Second
)

// execShutdownGrace bounds the wait for live shells to be signalled and their
// ends recorded; it matches the pump's own bound on closing a shell.
const execShutdownGrace = 10 * time.Second

// shutdownGrace bounds how long a signalled process waits for in-flight
// requests, inside the ten seconds an orchestrator allows before SIGKILL.
const shutdownGrace = 5 * time.Second

// timelineGrace bounds the history's final write, after the watcher stopped.
const timelineGrace = 2 * time.Second

// timelineHeldWait is how long startup waits for a previous process, such as
// the task a start-first update replaces, to let go of the timeline.
const timelineHeldWait = 15 * time.Second

// runHealthcheck probes the server's liveness with the configuration the
// server itself would load, so a listen address, base path or TLS set in any
// source is the one probed.
func runHealthcheck(flags *config.Flags) int {
	cfg, fc, _, err := config.LoadFlagged(flags)
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
		return 1
	}

	tlsEnabled := config.LoadTLS(flags, fc).Enabled()

	target, err := healthcheckURL(cfg.ListenAddr, cfg.BasePath, tlsEnabled)
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
		return 1
	}

	if err := probeReady(target, tlsEnabled); err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
		return 1
	}

	return 0
}

// healthcheckURL is where readiness answers from inside the server's own
// container: a wildcard or empty listen host is reached over loopback.
func healthcheckURL(listenAddr, basePath string, tlsEnabled bool) (string, error) {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "", fmt.Errorf("listen address %q: %w", listenAddr, err)
	}

	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "localhost"
	}

	scheme := "http"
	if tlsEnabled {
		scheme = "https"
	}

	target := url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(host, port),
		Path:   basePath + "/-/health",
	}

	return target.String(), nil
}

// clientCertTLS verifies any certificate a client presents against pool, but
// admits one that presents none: the healthcheck has no certificate, and
// CertProvider refuses every authenticated route to a caller without one.
func clientCertTLS(pool *x509.CertPool) *tls.Config {
	return &tls.Config{ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven}
}

func probeReady(target string, tlsEnabled bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}

	// No Proxy: the listen address is the server's own, never one a proxy reaches.
	transport := &http.Transport{}
	if tlsEnabled {
		// The probe dials the listen address, which the certificate need not name.
		transport.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec // own listener
		}
	}

	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}

	return nil
}

// newMetaMux serves the meta endpoints at the root and, as the full router
// does, under the base path, where `cetacean healthcheck` probes. A nil
// metrics handler leaves /-/metrics unrouted.
func newMetaMux(
	basePath string,
	health, ready http.HandlerFunc,
	metrics http.Handler,
) *http.ServeMux {
	mux := http.NewServeMux()
	for _, prefix := range slices.Compact([]string{"", basePath}) {
		mux.HandleFunc("GET "+prefix+"/-/health", health)
		mux.HandleFunc("GET "+prefix+"/-/ready", ready)
		if metrics != nil {
			mux.Handle("GET "+prefix+"/-/metrics", metrics)
		}
	}

	return mux
}

// serveDualListeners runs two HTTP servers for tsnet mode:
//   - the full router on the tsnet listener, which terminates TLS itself
//   - meta endpoints only on the regular listener, in plain HTTP (health checks
//     from Docker, scrapes from the overlay network)
func serveDualListeners(
	ctx context.Context,
	cfg *config.Config,
	router http.Handler,
	h *api.Handlers,
	tsnetLn net.Listener,
	closeStreams func(),
) error {
	var selfMetrics http.Handler
	if cfg.SelfMetrics {
		selfMetrics = metrics.Handler()
	}

	metaServer := &http.Server{
		Addr:        cfg.ListenAddr,
		Handler:     newMetaMux(cfg.BasePath, h.HandleHealth, h.HandleReady, selfMetrics),
		ReadTimeout: serverReadTimeout,
		IdleTimeout: serverIdleTimeout,
	}

	appServer := &http.Server{
		Handler:      router,
		ReadTimeout:  serverReadTimeout,
		WriteTimeout: 0,
		IdleTimeout:  serverIdleTimeout,
	}
	appServer.RegisterOnShutdown(closeStreams)

	// Graceful shutdown of both servers; see drained above.
	drained := make(chan struct{})

	go func() { //nolint:gosec // G118: context.Background is correct here — ctx is done, we need a fresh timeout
		defer close(drained)

		<-ctx.Done()
		slog.InfoContext(ctx, "shutting down", "cause", context.Cause(ctx))
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer shutdownCancel()
		if err := appServer.Shutdown(shutdownCtx); err != nil {
			slog.ErrorContext(ctx, "tsnet server shutdown error", "error", err)
		}
		if err := metaServer.Shutdown(shutdownCtx); err != nil {
			slog.ErrorContext(ctx, "meta server shutdown error", "error", err)
		}
	}()

	// A failing meta server ends the process as the main listener does: an
	// exit fails the task at once, where a failing HEALTHCHECK takes the start
	// period plus its retries, and outside Swarm nothing restarts a container
	// for being unhealthy. Closing the app server is what ends Serve below.
	metaFailed := make(chan error, 1)
	go func() {
		slog.InfoContext(ctx, "meta server started", "listen_addr", cfg.ListenAddr)
		if err := metaServer.ListenAndServe(); err != http.ErrServerClosed {
			metaFailed <- err
			_ = appServer.Close()
		}
	}()

	// Serve full router on tsnet listener (blocking)
	slog.InfoContext(ctx, "tsnet server started", "auth", "tailscale")
	if err := appServer.Serve(tsnetLn); err != http.ErrServerClosed {
		return fmt.Errorf("tsnet server error: %w", err)
	}

	select {
	case err := <-metaFailed:
		return fmt.Errorf("meta server error: %w", err)
	case <-drained:
	}

	return nil
}

// mcpDeps bundles the runtime objects setupMCP needs. The split between
// config sources (cfg/authMode — each loaded separately in main) and runtime
// objects is preserved so callers don't have to wedge unrelated runtime state
// onto config structs.
type mcpDeps struct {
	cfg          *config.Config
	hosts        auth.HostSet
	cors         *api.CORSConfig
	authMode     string
	authProvider auth.Provider

	// issuer is resolved once in main, so the authorization server advertises
	// the same URL the MCP tool icons are built from rather than both sides
	// deriving it and hoping they agree.
	issuer string

	// dataDirReady reports whether main managed to create storage.data_dir, so
	// the authorization server is told whether its store can persist rather
	// than finding out by trying again.
	dataDirReady bool

	shared       *core.Core
	writeClient  mcp.DockerWriteClient
	logs         mcp.LogStreamer
	acl          *acl.Evaluator
	rec          mcp.RecommendationEngine
	prometheus   *promapi.Client
	images       *imagecheck.Checker
	attestations *attestations.Store
	tracer       oteltrace.Tracer
}

// setupOAuth builds the OAuth 2.1 authorization server, or returns nil when the
// deployment did not ask for one. It is opt-in because a token issuer should
// never appear as a side effect of enabling something else.
func setupOAuth(d mcpDeps) *oauth.Server {
	if !d.cfg.OAuth.Enabled {
		return nil
	}

	// A configured key has already been rejected unless it decodes, so it
	// arrives here as key material or not at all.
	signingKey, _ := config.SigningKeyBytes(d.cfg.OAuth.SigningKey)
	if len(signingKey) == 0 {
		signingKey = make([]byte, 32)
		_, _ = rand.Read(signingKey)
		slog.Warn(
			"OAuth signing key auto-generated; tokens won't survive restarts. Set CETACEAN_OAUTH_SIGNING_KEY, or CETACEAN_OAUTH_SIGNING_KEY_FILE to read it from a file, for stable tokens.",
		)
	}

	// Refresh tokens outlive the process only if the data directory is writable.
	// An empty path keeps both stores in memory, which is what an unwritable one
	// means; main has already warned about it.
	statePath := ""
	if d.dataDirReady {
		statePath = filepath.Join(d.cfg.DataDir, "oauth-tokens.json")
	}

	// The API comes first, so a client sending no RFC 8707 resource indicator
	// gets a token for the deployment it pointed at; with oauth.api_tokens off,
	// MCP is the only resource. The two are separate audiences even though one
	// path lies under the other: MCP access does not grant DELETE /services/{id}.
	var resources []oauth.Resource
	if d.cfg.OAuth.APITokens {
		resources = append(resources, oauth.Resource{
			Path:  "",
			Realm: "cetacean",
			Name:  "Cetacean API",
		})
	}
	if d.cfg.MCP.Enabled {
		resources = append(resources, oauth.Resource{
			Path:  mcp.MountPath,
			Realm: "cetacean-mcp",
			Name:  "Cetacean MCP",
		})
	}

	srv := oauth.NewServer(oauth.ServerConfig{
		Issuer:        d.issuer,
		BasePath:      d.cfg.BasePath,
		Resources:     resources,
		OAuth:         d.cfg.OAuth,
		SigningKey:    signingKey,
		StatePath:     statePath,
		GrantSnapshot: d.acl.SnapshotGrants,
	})

	slog.Info("OAuth 2.1 authorization server enabled",
		"issuer", d.issuer, "resources", srv.ResourceIdentifiers())

	if !d.cfg.MCP.Enabled && !d.cfg.OAuth.APITokens {
		slog.Warn(
			"the OAuth server is enabled but nothing consumes it: mcp.enabled is false and oauth.api_tokens is off, so it issues tokens for no reachable resource.",
		)
	}

	return srv
}

// startImageCheck starts the registry image check, returning nil when it is
// off so nothing dials a registry and nothing reports an answer.
func startImageCheck(
	ctx context.Context,
	cfg *config.Config,
	services func() []swarm.Service,
	ready <-chan struct{},
) *imagecheck.Checker {
	if !cfg.ImageCheck {
		slog.InfoContext(ctx, "image check disabled")

		return nil
	}

	checker := imagecheck.New(services)
	go checker.RunAfter(ctx, ready)
	slog.InfoContext(ctx, "image check enabled")

	return checker
}

// startImageAttestations returns the attestation store, or nil when it is
// off, which every consumer reads as disabled.
func startImageAttestations(cfg *config.Config) *attestations.Store {
	if !cfg.ImageAttestations {
		slog.Info("image attestations disabled")

		return nil
	}

	slog.Info("image attestations enabled")

	// A client timeout would cut off a large SBOM mid-read; the store bounds
	// the whole fetch, and a registry still has to start answering promptly.
	transport := imagecheck.GuardedTransport()
	transport.ResponseHeaderTimeout = 10 * time.Second

	return attestations.NewStore(imagecheck.NewClient(&http.Client{Transport: transport}))
}

// setupMCP builds the MCP HTTP handler when CETACEAN_MCP=true, or nil when
// disabled. The caller must invoke the returned cleanup at shutdown so the
// cache change listener detaches before the cache is torn down. The
// authorization server arrives as the narrow interface MCP consumes.
func setupMCP(
	d mcpDeps,
	tokenVerifier mcp.TokenVerifier,
	resource string,
) (http.Handler, func(), error) {
	if !d.cfg.MCP.Enabled {
		return nil, func() {}, nil
	}

	// fs.Sub strips the embed prefix, so internal/mcp sees one directory per
	// widget at the root, which is how it derives widget names. A build that
	// skipped `npm run build:widgets` yields an empty FS, and the server then
	// advertises no UI extension rather than promising what it cannot serve.
	widgets, err := fs.Sub(widgetDist, "frontend/dist-widgets")
	if err != nil {
		slog.Warn("widget bundles unavailable; MCP Apps widgets disabled", "error", err)
	}

	// A nil *promapi.Client stored in the interface would be a non-nil
	// MetricsQuerier holding nothing, and get_metrics would call through it
	// instead of reporting that Prometheus is unconfigured.
	var metricsQuerier mcp.MetricsQuerier
	if d.prometheus != nil {
		metricsQuerier = d.prometheus
	}

	var imageDigests cluster.ImageDigests
	if d.images != nil {
		imageDigests = d.images
	}

	var imageAttestations cluster.AttestationSource
	if d.attestations != nil {
		imageAttestations = d.attestations
	}

	mcpSrv, err := mcp.New(d.shared, mcp.Options{
		WriteClient:     d.writeClient,
		Logs:            d.logs,
		ACL:             d.acl,
		Config:          d.cfg.MCP,
		GlobalOpsLevel:  d.cfg.OperationsLevel,
		OAuth:           tokenVerifier,
		Resource:        resource,
		AuthMode:        d.authMode,
		AuthProvider:    d.authProvider,
		Recommendations: d.rec,
		Prometheus:      metricsQuerier,
		ImageDigests:    imageDigests,
		Attestations:    imageAttestations,
		AllowedOrigins:  d.cfg.CORSOrigins,
		PublicURL:       d.cfg.PublicURL,
		Hosts:           d.hosts,
		IconBaseURL:     d.issuer + d.cfg.BasePath,
		Tracer:          d.tracer,
		Widgets:         widgets,
		DashboardURL:    d.issuer + d.cfg.BasePath,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("MCP server setup failed: %w", err)
	}
	slog.Info("MCP server enabled",
		"operations_level", d.cfg.MCP.EffectiveOperationsLevel(d.cfg.OperationsLevel),
		"protocol_versions", mcp.SupportedProtocolVersions)

	// A browser-based MCP client needs its origin named: the Origin guard
	// matches exactly, so neither an empty list nor "*" admits one.
	if !d.cors.Enabled() {
		slog.Warn(
			"MCP Origin guard active with no allowlist: browser-based MCP clients (e.g. MCP Inspector) will be rejected with 403. Set CETACEAN_CORS_ORIGINS to the origins they run on. Non-browser MCP clients send no Origin and are unaffected.",
		)
	} else if d.cors.Wildcard() {
		slog.Warn(
			"MCP Origin guard does not accept a wildcard: browser-based MCP clients (e.g. MCP Inspector) will be rejected with 403 on every call. List the origins they run on instead. Non-browser MCP clients send no Origin and are unaffected.",
		)
	}

	return mcpSrv.Handler(), mcpSrv.Close, nil
}

// mcpInClear reports whether bearer tokens and upstream credentials reach /mcp
// unencrypted. An https public URL means a proxy terminates TLS in front of us.
func mcpInClear(mcpEnabled bool, authMode string, tlsEnabled bool, publicURL string) bool {
	if !mcpEnabled || authMode == "none" || tlsEnabled {
		return false
	}

	u, err := url.Parse(publicURL)

	return err != nil || u.Scheme != "https"
}

// hostGuardWarning describes what Host the router admits when it listens
// beyond loopback and nothing names it, or is empty when either is not so.
func hostGuardWarning(listenAddr, publicURL string, allowed, tsnetDomains []string) string {
	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil || publicURL != "" || len(allowed) > 0 || len(tsnetDomains) > 0 ||
		host != "" && auth.IsLoopbackHost(host) {
		return ""
	}

	admitted := "an IP address or localhost"
	if names := allowedHosts(listenAddr, nil); len(names) > 0 {
		admitted = "an IP address, localhost or " + strings.Join(names, ", ")
	}

	return "neither server.public_url nor server.allowed_hosts is set, so only requests whose " +
		"Host is " + admitted + " are answered; any other name gets 421. " +
		"Set them to every name Cetacean is reached by."
}

// allowedHosts are the names, beyond server.public_url's, the router answers
// for: a listen host given by name, and the tailnet names a tsnet node serves.
func allowedHosts(listenAddr string, tsnetDomains []string) []string {
	hosts := slices.Clone(tsnetDomains)

	if host, _, err := net.SplitHostPort(listenAddr); err == nil && host != "" &&
		net.ParseIP(host) == nil {
		hosts = append(hosts, host)
	}

	return hosts
}

// startExec arms the exec routes. The close it returns waits, once ctx is done,
// for every shell to be signalled and its end recorded, then closes the audit log.
func startExec(
	ctx context.Context,
	cfg *config.Config,
	handlers *api.Handlers,
	dockerClient *docker.Client,
	aclEval *acl.Evaluator,
) (func(), error) {
	auditLog, closeAudit, err := openAuditLog(cfg.Audit)
	if err != nil {
		return nil, fmt.Errorf("audit log %s not opened: %w", cfg.Audit.Output, err)
	}

	self, err := exec.NewSelf(ctx, dockerClient)
	if err != nil {
		closeAudit()
		return nil, fmt.Errorf("own container not identifiable; refusing exec: %w", err)
	}

	manager := exec.NewManager(exec.ManagerConfig{
		Limits: exec.Limits{
			MaxSessions:    cfg.Exec.MaxSessions,
			MaxPerIdentity: cfg.Exec.MaxSessionsPerIdentity,
			IdleTimeout:    cfg.Exec.IdleTimeout,
			MaxDuration:    cfg.Exec.MaxDuration,
		},
		Audit:            auditLog,
		PolicyGeneration: aclEval.PolicyGeneration,
		Authorize:        handlers.ExecAuthorizer(),
	})
	go manager.Run(ctx)

	sessionsEnded := make(chan struct{})
	go func() {
		defer close(sessionsEnded)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), execShutdownGrace)
		defer cancel()
		manager.Shutdown(shutdownCtx)
	}()

	handlers.SetExec(api.ExecDeps{
		Manager:    manager,
		Transports: []exec.Transport{&exec.Local{Docker: dockerClient}},
		Self:       self.Check,
	})

	return func() {
		<-sessionsEnded
		closeAudit()
	}, nil
}

// openAuditLog opens audit.output, reopening a file on SIGHUP for rotation.
func openAuditLog(cfg config.AuditConfig) (audit.Logger, func(), error) {
	if !cfg.Enabled {
		return audit.Nop{}, func() {}, nil
	}
	if cfg.Output == "stdout" {
		return audit.NewStream(os.Stdout), func() {}, nil
	}

	file, err := audit.OpenFile(cfg.Output)
	if err != nil {
		return nil, nil, err
	}

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			if err := file.Reopen(); err != nil {
				slog.Error("audit log not reopened", "output", cfg.Output, "error", err)
			}
		}
	}()

	return file, func() { signal.Stop(hup); _ = file.Close() }, nil
}
