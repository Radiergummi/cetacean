package main

import (
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/swarm"

	"github.com/radiergummi/cetacean/internal/config"
)

// Off, the check never starts, so not even the service list is read.
func TestImageCheckOffStartsNothing(t *testing.T) {
	services := func() []swarm.Service {
		t.Error("the services were listed with the image check off")

		return nil
	}

	ready := make(chan struct{})
	close(ready)

	if got := startImageCheck(t.Context(), &config.Config{}, services, ready); got != nil {
		t.Errorf("startImageCheck = %v, want nil", got)
	}
}

func TestHealthcheckURL(t *testing.T) {
	cases := []struct {
		listen, basePath string
		tls              bool
		want             string
	}{
		{":9000", "", false, "http://localhost:9000/-/health"},
		{"0.0.0.0:9000", "", false, "http://localhost:9000/-/health"},
		{"[::]:9000", "/cetacean", false, "http://localhost:9000/cetacean/-/health"},
		{"127.0.0.1:9000", "", true, "https://127.0.0.1:9000/-/health"},
		{"[::1]:9000", "", false, "http://[::1]:9000/-/health"},
	}
	for _, tc := range cases {
		got, err := healthcheckURL(tc.listen, tc.basePath, tc.tls)
		if err != nil {
			t.Errorf("%q: %v", tc.listen, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.listen, got, tc.want)
		}
	}
}

// The probe must find the server wherever the configuration put it, including
// settings that come only from the config file.
func TestRunHealthcheckReadsTheConfigFile(t *testing.T) {
	t.Setenv("CETACEAN_LISTEN_ADDR", "")
	t.Setenv("CETACEAN_BASE_PATH", "")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewUnstartedServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/cetacean/-/health" {
				http.NotFound(w, r)
				return
			}
		}),
	)
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)

	path := filepath.Join(t.TempDir(), "cetacean.toml")
	toml := fmt.Sprintf("[server]\nlisten_addr = %q\nbase_path = \"/cetacean\"\n", listener.Addr())
	if err := os.WriteFile(path, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := runHealthcheck(&config.Flags{Config: path}); code != 0 {
		t.Errorf("healthcheck exit = %d, want 0", code)
	}
}

// Go reads the proxy environment once per process, so the probe runs in a
// child started with HTTP_PROXY set; a probe sent through it gets a 502.
func TestProbeReadyIgnoresTheProxyEnvironment(t *testing.T) {
	if target := os.Getenv("CETACEAN_TEST_PROBE_TARGET"); target != "" {
		if err := probeReady(target, false); err != nil {
			t.Fatal(err)
		}
		return
	}

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(server.Close)

	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command( //nolint:gosec // re-runs this test binary
		os.Args[0],
		"-test.run=^TestProbeReadyIgnoresTheProxyEnvironment$",
	)
	// Go never proxies localhost or a loopback IP, so the target must be
	// neither yet reach this host without a resolver: the unspecified address.
	// An inherited proxy setting, in either case, could exempt it.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return strings.HasSuffix(strings.ToLower(name), "_proxy")
	})
	cmd.Env = append(cmd.Env,
		"HTTP_PROXY="+proxy.URL,
		"CETACEAN_TEST_PROBE_TARGET=http://0.0.0.0:"+port+"/-/health",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("probe went through the proxy: %v\n%s", err, out)
	}
}

func TestProbeReadyOverTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(server.Close)

	if err := probeReady(server.URL+"/-/health", true); err != nil {
		t.Errorf("probe over TLS: %v", err)
	}
}

func TestProbeReadyInCertMode(t *testing.T) {
	server := httptest.NewUnstartedServer(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	)
	server.TLS = clientCertTLS(x509.NewCertPool())
	server.StartTLS()
	t.Cleanup(server.Close)

	if err := probeReady(server.URL+"/-/health", true); err != nil {
		t.Errorf("probe in cert mode: %v", err)
	}
}

// In tsnet mode only the meta listener sits on server.listen_addr, so it must
// answer where the probe asks once a base path is set.
func TestHealthcheckReachesTheTsnetMetaListener(t *testing.T) {
	ok := func(http.ResponseWriter, *http.Request) {}
	server := httptest.NewServer(newMetaMux("/cetacean", ok, ok, nil))
	t.Cleanup(server.Close)

	target, err := healthcheckURL(server.Listener.Addr().String(), "/cetacean", false)
	if err != nil {
		t.Fatal(err)
	}

	if err := probeReady(target, false); err != nil {
		t.Errorf("probe: %v", err)
	}
}

// The tailnet listener is out of reach of a Prometheus on the overlay network,
// so self-metrics must answer on the meta listener as they do everywhere else.
func TestTsnetMetaListenerServesSelfMetrics(t *testing.T) {
	ok := func(http.ResponseWriter, *http.Request) {}
	metrics := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})

	for _, tt := range []struct {
		name    string
		metrics http.Handler
		want    int
	}{
		{"enabled", metrics, http.StatusTeapot},
		{"disabled", nil, http.StatusNotFound},
	} {
		mux := newMetaMux("/cetacean", ok, ok, tt.metrics)
		for _, path := range []string{"/-/metrics", "/cetacean/-/metrics"} {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != tt.want {
				t.Errorf("%s: GET %s = %d, want %d", tt.name, path, rec.Code, tt.want)
			}
		}
	}
}

func TestAllowedHosts(t *testing.T) {
	tests := []struct {
		listen string
		tsnet  []string
		want   []string
	}{
		{":9000", nil, nil},
		{"0.0.0.0:9000", nil, nil},
		{"[::]:9000", nil, nil},
		{"10.0.0.5:9000", nil, nil},
		{"cetacean:9000", nil, []string{"cetacean"}},
		{":9000", []string{"cetacean.tailnet.ts.net"}, []string{"cetacean.tailnet.ts.net"}},
	}

	for _, tt := range tests {
		if got := allowedHosts(tt.listen, tt.tsnet); !slices.Equal(got, tt.want) {
			t.Errorf("allowedHosts(%q, %v) = %v, want %v", tt.listen, tt.tsnet, got, tt.want)
		}
	}
}

func TestHostGuardWarning(t *testing.T) {
	for _, tc := range []struct {
		listen, publicURL string
		allowed, tsnet    []string
		want              []string // substrings; nil means no warning
	}{
		{":9000", "", nil, nil, []string{"IP address", "localhost", "server.public_url", "server.allowed_hosts"}},
		{"0.0.0.0:9000", "", nil, nil, []string{"IP address"}},
		{"cetacean:9000", "", nil, nil, []string{"cetacean"}},
		{"127.0.0.1:9000", "", nil, nil, nil},
		{"localhost:9000", "", nil, nil, nil},
		{":9000", "https://swarm.example.com", nil, nil, nil},
		{":9000", "", []string{"swarm.lan"}, nil, nil},
		{":9000", "", nil, []string{"cetacean.tailnet.ts.net"}, nil},
	} {
		got := hostGuardWarning(tc.listen, tc.publicURL, tc.allowed, tc.tsnet)
		if tc.want == nil && got != "" {
			t.Errorf("%q: warned %q, want nothing", tc.listen, got)
		}
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%q: warning %q does not name %q", tc.listen, got, want)
			}
		}
	}
}

func TestMCPInClear(t *testing.T) {
	tests := []struct {
		name      string
		mcp       bool
		authMode  string
		tls       bool
		publicURL string
		want      bool
	}{
		{"no public url", true, "oidc", false, "", true},
		{"http public url", true, "oidc", false, "http://dash.example", true},
		{"https public url", true, "oidc", false, "https://dash.example", false},
		{"uppercase https scheme", true, "oidc", false, "HTTPS://dash.example", false},
		{"tls", true, "oidc", true, "", false},
		{"auth none", true, "none", false, "", false},
		{"mcp disabled", false, "oidc", false, "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mcpInClear(tt.mcp, tt.authMode, tt.tls, tt.publicURL); got != tt.want {
				t.Errorf("mcpInClear = %v, want %v", got, tt.want)
			}
		})
	}
}
