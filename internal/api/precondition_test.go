package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/swarm"
	"github.com/docker/docker/api/types/volume"

	"github.com/radiergummi/cetacean/internal/cache"

	"github.com/radiergummi/cetacean/internal/spec"
)

func TestPreconditionOnServiceEnv(t *testing.T) {
	spec.Satisfies(t,
		"http/rfc9110/if-match-is-evaluated-before-the-method",
		"http/rfc9110/a-false-if-match-stops-the-method",
		"http/rfc9110/a-failed-precondition-may-answer-412",
		"http/rfc9110/preconditions-are-evaluated-before-the-action",
	)

	// stubEnvWriteClient lets a PATCH that reaches the handler actually
	// succeed, so "admitted"/"unaffected" subtests can assert the real 200
	// rather than merely "not 412" — a check a handler-side panic would pass
	// just as well.
	stubEnvWriteClient := &mockWriteClient{
		updateServiceEnvFn: func(
			_ context.Context,
			id string,
			env map[string]string,
		) (swarm.Service, error) {
			envSlice := make([]string, 0, len(env))
			for k, v := range env {
				envSlice = append(envSlice, k+"="+v)
			}
			return swarm.Service{
				ID:      id,
				Version: swarm.Version{Index: 8},
				Spec: swarm.ServiceSpec{
					Annotations: swarm.Annotations{Name: "web"},
					TaskTemplate: swarm.TaskSpec{
						ContainerSpec: &swarm.ContainerSpec{Env: envSlice},
					},
				},
			}, nil
		},
	}

	newServer := func(t *testing.T) (http.Handler, string) {
		t.Helper()
		c := cache.New(nil)
		c.SetService(swarm.Service{
			ID:      "svc1",
			Version: swarm.Version{Index: 7},
			Spec: swarm.ServiceSpec{
				Annotations: swarm.Annotations{Name: "web"},
				TaskTemplate: swarm.TaskSpec{
					ContainerSpec: &swarm.ContainerSpec{Env: []string{"A=1"}},
				},
			},
		})
		router := newTestRouterWithCache(t, c, withWriteClient(stubEnvWriteClient))

		req := httptest.NewRequest("GET", "/services/svc1/env", nil)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET status = %d, want 200", rec.Code)
		}
		return router, rec.Header().Get("ETag")
	}

	patch := func(t *testing.T, router http.Handler, ifMatch string) int {
		t.Helper()
		req := httptest.NewRequest("PATCH", "/services/svc1/env",
			strings.NewReader(`{"B":"2"}`))
		req.Header.Set("Content-Type", "application/merge-patch+json")
		req.Header.Set("Accept", "application/json")
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}

	t.Run("matching If-Match is admitted", func(t *testing.T) {
		router, etag := newServer(t)
		if got := patch(t, router, etag); got != http.StatusOK {
			t.Errorf("status = %d, want 200 with a matching If-Match", got)
		}
	})

	t.Run("stale If-Match is refused", func(t *testing.T) {
		router, _ := newServer(t)
		if got := patch(t, router, `"stale"`); got != http.StatusPreconditionFailed {
			t.Errorf("status = %d, want 412", got)
		}
	})

	t.Run("weak validator is refused", func(t *testing.T) {
		router, etag := newServer(t)
		weak := `W/` + etag
		if got := patch(t, router, weak); got != http.StatusPreconditionFailed {
			t.Errorf("status = %d, want 412 — weak validators never match If-Match", got)
		}
	})

	t.Run("absent If-Match changes nothing", func(t *testing.T) {
		router, _ := newServer(t)
		if got := patch(t, router, ""); got != http.StatusOK {
			t.Errorf("status = %d, want 200 with no If-Match header", got)
		}
	})

	t.Run("wildcard on a missing resource is 404 not 412", func(t *testing.T) {
		router := newTestRouterWithCache(t, cache.New(nil))
		req := httptest.NewRequest("PATCH", "/services/gone/env",
			strings.NewReader(`{"B":"2"}`))
		req.Header.Set("Content-Type", "application/merge-patch+json")
		req.Header.Set("If-Match", "*")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404 (RFC 9110 §13.2.1)", rec.Code)
		}
	})
}

// preconditionEndpoint is one paired (GET, write) endpoint of the round-trip
// table below.
type preconditionEndpoint struct {
	name        string
	getPath     string
	writeMethod string
	writePath   string
	body        string
	contentType string

	// wantStatus is the status the write answers when its precondition holds.
	// Always a concrete status: "not 412" would also pass on a 500.
	wantStatus int
}

// pairedEndpoints is every path carrying both a GET and a write method, and so
// every path declaring an If-Match precondition. The three collection creates
// are absent: their paired GET is a collection whose ETag turns over on any
// member change. /services/{id}/healthcheck appears twice, for PUT and PATCH.
var pairedEndpoints = []preconditionEndpoint{
	{
		"annotation", "/annotations/" + seededAnnotationID, "PATCH",
		"/annotations/" + seededAnnotationID,
		`{"text":"load test stopped"}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"annotation (DELETE)", "/annotations/" + seededAnnotationID, "DELETE",
		"/annotations/" + seededAnnotationID, "", "", http.StatusNoContent,
	},
	{
		"service env", "/services/svc1/env", "PATCH", "/services/svc1/env",
		`{"B":"2"}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"service labels", "/services/svc1/labels", "PATCH", "/services/svc1/labels",
		`{"x":"y"}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"service resources", "/services/svc1/resources", "PATCH", "/services/svc1/resources",
		`{"Limits":{"MemoryBytes":1024}}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"service healthcheck (PUT)", "/services/svc1/healthcheck",
		"PUT", "/services/svc1/healthcheck",
		`{"Test":["CMD","true"]}`, "application/json", http.StatusOK,
	},
	{
		"service healthcheck (PATCH)", "/services/svc1/healthcheck",
		"PATCH", "/services/svc1/healthcheck",
		`{"Retries":5}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"service placement", "/services/svc1/placement", "PUT", "/services/svc1/placement",
		`{"Constraints":["node.role==worker"]}`, "application/json", http.StatusOK,
	},
	{
		"service ports", "/services/svc1/ports", "PATCH", "/services/svc1/ports",
		`{"ports":[{"Protocol":"tcp","TargetPort":80,"PublishedPort":8080}]}`,
		"application/merge-patch+json", http.StatusOK,
	},
	{
		"service update policy", "/services/svc1/update-policy",
		"PATCH", "/services/svc1/update-policy",
		`{"Parallelism":2}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"service rollback policy", "/services/svc1/rollback-policy",
		"PATCH", "/services/svc1/rollback-policy",
		`{"Parallelism":3}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"service log driver", "/services/svc1/log-driver", "PATCH", "/services/svc1/log-driver",
		`{"Name":"json-file"}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"service configs", "/services/svc1/configs", "PATCH", "/services/svc1/configs",
		`{"configs":[{"configID":"cfg1","configName":"app-config","fileName":""}]}`,
		"application/merge-patch+json", http.StatusOK,
	},
	{
		"service secrets", "/services/svc1/secrets", "PATCH", "/services/svc1/secrets",
		`{"secrets":[{"secretID":"sec1","secretName":"app-secret","fileName":""}]}`,
		"application/merge-patch+json", http.StatusOK,
	},
	{
		"service networks", "/services/svc1/networks", "PATCH", "/services/svc1/networks",
		`{"networks":[{"target":"net1"}]}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"service mounts", "/services/svc1/mounts", "PATCH", "/services/svc1/mounts",
		`{"mounts":[{"Type":"volume","Source":"vol1","Target":"/data"}]}`,
		"application/merge-patch+json", http.StatusOK,
	},
	{
		"service container config", "/services/svc1/container-config",
		"PATCH", "/services/svc1/container-config",
		`{"user":"nobody"}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"service endpoint mode", "/services/svc1/endpoint-mode",
		"PUT", "/services/svc1/endpoint-mode",
		`{"mode":"dnsrr"}`, "application/json", http.StatusOK,
	},
	{
		"service", "/services/svc1", "DELETE", "/services/svc1",
		"", "", http.StatusNoContent,
	},
	{
		"node labels", "/nodes/node1/labels", "PATCH", "/nodes/node1/labels",
		`{"zone":"eu"}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"node role", "/nodes/node1/role", "PUT", "/nodes/node1/role",
		`{"role":"worker"}`, "application/json", http.StatusOK,
	},
	{
		"node", "/nodes/node1", "DELETE", "/nodes/node1",
		"", "", http.StatusNoContent,
	},
	{
		"config labels", "/configs/cfg1/labels", "PATCH", "/configs/cfg1/labels",
		`{"tier":"web"}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"config", "/configs/cfg1", "DELETE", "/configs/cfg1",
		"", "", http.StatusNoContent,
	},
	{
		"secret labels", "/secrets/sec1/labels", "PATCH", "/secrets/sec1/labels",
		`{"tier":"web"}`, "application/merge-patch+json", http.StatusOK,
	},
	{
		"secret", "/secrets/sec1", "DELETE", "/secrets/sec1",
		"", "", http.StatusNoContent,
	},
	{
		"network", "/networks/net1", "DELETE", "/networks/net1",
		"", "", http.StatusNoContent,
	},
	{
		"volume", "/volumes/vol1", "DELETE", "/volumes/vol1",
		"", "", http.StatusNoContent,
	},
	{
		"task", "/tasks/task1", "DELETE", "/tasks/task1",
		"", "", http.StatusNoContent,
	},
	{
		"stack", "/stacks/demo", "DELETE", "/stacks/demo",
		"", "", http.StatusOK,
	},
	{
		"plugin", "/plugins/plug1", "DELETE", "/plugins/plug1",
		"", "", http.StatusNoContent,
	},
}

// Reads each endpoint declaring a precondition, then drives its write twice:
// with the ETag the read returned, and with a strong tag that cannot match. The
// mismatched row catches a route that never got its precond wrapper; the
// matching row proves it is conditioned on this URI's representation.
func TestPreconditionRoundTripsForEveryPairedEndpoint(t *testing.T) {
	write := func(t *testing.T, router http.Handler, tc preconditionEndpoint, ifMatch string) int {
		t.Helper()

		var body io.Reader
		if tc.body != "" {
			body = strings.NewReader(tc.body)
		}

		req := httptest.NewRequest(tc.writeMethod, tc.writePath, body)
		req.Header.Set("If-Match", ifMatch)
		req.Header.Set("Accept", "application/json")
		if tc.contentType != "" {
			req.Header.Set("Content-Type", tc.contentType)
		}

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		return rec.Code
	}

	readETag := func(t *testing.T, router http.Handler, path string) string {
		t.Helper()

		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200; body: %s", path, rec.Code, rec.Body.String())
		}

		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("GET %s returned no ETag", path)
		}

		return etag
	}

	for _, tc := range pairedEndpoints {
		t.Run(tc.name+"/matching If-Match is admitted", func(t *testing.T) {
			router := newSeededTestRouter(t)
			etag := readETag(t, router, tc.getPath)

			if got := write(t, router, tc, etag); got != tc.wantStatus {
				t.Errorf(
					"%s %s = %d, want %d with the ETag its own GET just returned",
					tc.writeMethod, tc.writePath, got, tc.wantStatus,
				)
			}
		})

		t.Run(tc.name+"/mismatched If-Match is refused", func(t *testing.T) {
			router := newSeededTestRouter(t)

			if got := write(t, router, tc, `"bogus-etag"`); got != http.StatusPreconditionFailed {
				t.Errorf(
					"%s %s = %d, want 412 — the route declares no precondition",
					tc.writeMethod, tc.writePath, got,
				)
			}
		})
	}
}

// seededStack is the stack namespace every seeded resource is labelled with,
// which is what makes GET /stacks/demo resolve — stacks are derived from
// labels rather than stored.
const seededStack = "demo"

// seededService is the one service in the fixture, carrying every spec
// section a paired sub-resource reads so no representation renders from a
// nil pointer and passes for the wrong reason.
func seededService() swarm.Service {
	replicas := uint64(2)
	stopGrace := 10 * time.Second

	return swarm.Service{
		ID:      "svc1",
		Version: swarm.Version{Index: 7},
		Spec: swarm.ServiceSpec{
			Annotations: swarm.Annotations{
				Name: "web",
				Labels: map[string]string{
					"com.docker.stack.namespace": seededStack,
					"tier":                       "frontend",
				},
			},
			Mode: swarm.ServiceMode{
				Replicated: &swarm.ReplicatedService{Replicas: &replicas},
			},
			UpdateConfig:   &swarm.UpdateConfig{Parallelism: 1},
			RollbackConfig: &swarm.UpdateConfig{Parallelism: 1},
			EndpointSpec: &swarm.EndpointSpec{
				Mode: swarm.ResolutionModeVIP,
				Ports: []swarm.PortConfig{
					{Protocol: swarm.PortConfigProtocolTCP, TargetPort: 80, PublishedPort: 8080},
				},
			},
			TaskTemplate: swarm.TaskSpec{
				Networks:  []swarm.NetworkAttachmentConfig{{Target: "net1"}},
				Resources: &swarm.ResourceRequirements{},
				Placement: &swarm.Placement{Constraints: []string{"node.role==worker"}},
				LogDriver: &swarm.Driver{Name: "json-file"},
				ContainerSpec: &swarm.ContainerSpec{
					Image:           "nginx:1.27",
					Env:             []string{"A=1"},
					User:            "root",
					StopGracePeriod: &stopGrace,
					Healthcheck:     &container.HealthConfig{Retries: 3},
					Mounts: []mount.Mount{
						{Type: mount.TypeVolume, Source: "vol1", Target: "/data"},
					},
					Configs: []*swarm.ConfigReference{{
						ConfigID:   "cfg1",
						ConfigName: "app-config",
						File:       &swarm.ConfigReferenceFileTarget{Name: "/app-config"},
					}},
					Secrets: []*swarm.SecretReference{{
						SecretID:   "sec1",
						SecretName: "app-secret",
						File: &swarm.SecretReferenceFileTarget{
							Name: "/run/secrets/app-secret",
						},
					}},
					DNSConfig: &swarm.DNSConfig{Nameservers: []string{"1.1.1.1"}},
				},
			},
		},
	}
}

// seededWriteClient accepts every write in pairedEndpoints. The returned
// resources are minimal on purpose — the round trip asserts the status the
// write reaches, not what it echoes back.
func seededWriteClient() *mockWriteClient {
	updated := func(id string) (swarm.Service, error) {
		return swarm.Service{
			ID:      id,
			Version: swarm.Version{Index: 8},
			Spec:    swarm.ServiceSpec{Annotations: swarm.Annotations{Name: "web"}},
		}, nil
	}
	node := func(id string) (swarm.Node, error) {
		return swarm.Node{ID: id, Version: swarm.Version{Index: 8}}, nil
	}

	return &mockWriteClient{
		removeServiceFn: func(context.Context, string) error { return nil },
		updateServiceEndpointModeFn: func(_ context.Context, id string, _ swarm.ResolutionMode) (swarm.Service, error) {
			return updated(id)
		},
		updateServiceSpecFn: func(_ context.Context, id string, _ swarm.ServiceSpec) (swarm.Service, error) {
			return updated(id)
		},
		updateServiceEnvFn: func(_ context.Context, id string, _ map[string]string) (swarm.Service, error) {
			return updated(id)
		},
		updateServiceLabelsFn: func(_ context.Context, id string, _ map[string]string) (swarm.Service, error) {
			return updated(id)
		},
		updateServiceHealthcheckFn: func(_ context.Context, id string, _ *container.HealthConfig) (swarm.Service, error) {
			return updated(id)
		},
		updateServicePlacementFn: func(_ context.Context, id string, _ *swarm.Placement) (swarm.Service, error) {
			return updated(id)
		},
		updateServicePortsFn: func(_ context.Context, id string, _ []swarm.PortConfig) (swarm.Service, error) {
			return updated(id)
		},
		updateServiceConfigsFn: func(_ context.Context, id string, _ []*swarm.ConfigReference) (swarm.Service, error) {
			return updated(id)
		},
		updateServiceSecretsFn: func(_ context.Context, id string, _ []*swarm.SecretReference) (swarm.Service, error) {
			return updated(id)
		},
		updateServiceNetworksFn: func(_ context.Context, id string, _ []swarm.NetworkAttachmentConfig) (swarm.Service, error) {
			return updated(id)
		},
		updateServiceMountsFn: func(_ context.Context, id string, _ []mount.Mount) (swarm.Service, error) {
			return updated(id)
		},
		updateNodeLabelsFn: func(_ context.Context, id string, _ map[string]string) (swarm.Node, error) {
			return node(id)
		},
		updateNodeRoleFn: func(_ context.Context, id string, _ swarm.NodeRole) (swarm.Node, error) {
			return node(id)
		},
		removeNodeFn:   func(context.Context, string, bool) error { return nil },
		removeConfigFn: func(context.Context, string) error { return nil },
		updateConfigLabelsFn: func(_ context.Context, id string, _ map[string]string) (swarm.Config, error) {
			return swarm.Config{ID: id}, nil
		},
		removeSecretFn: func(context.Context, string) error { return nil },
		updateSecretLabelsFn: func(_ context.Context, id string, _ map[string]string) (swarm.Secret, error) {
			return swarm.Secret{ID: id}, nil
		},
		removeTaskFn:    func(context.Context, string) error { return nil },
		removeNetworkFn: func(context.Context, string) error { return nil },
		removeVolumeFn:  func(context.Context, string, bool) error { return nil },
	}
}

// Covers the one builder that reads the daemon rather than the cache. A plugin
// genuinely gone is the resource's own 404 (RFC 9110 §13.2.1), and that 404 has
// to hold even if the plugin comes back; an unreachable daemon instead leaves
// the condition unevaluable.
func TestPreconditionDistinguishesAnUnreachableBackend(t *testing.T) {
	cases := []struct {
		name       string
		inspectErr error
		removeErr  error
		wantStatus int
	}{
		{"missing plugin", cerrdefs.ErrNotFound, cerrdefs.ErrNotFound, http.StatusNotFound},
		{"daemon unavailable", cerrdefs.ErrUnavailable, nil, http.StatusServiceUnavailable},
		{"unexpected failure", errors.New("boom"), nil, http.StatusInternalServerError},
		// The remove would succeed: the plugin was installed between the two
		// reads. A 204 here is a write nothing compared the validator against.
		{"installed since the inspect", cerrdefs.ErrNotFound, nil, http.StatusNotFound},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := cache.New(nil)
			router := newTestRouterWithCache(t, c, withPluginClient(&mockPluginClient{
				pluginInspectFn: func(context.Context, string) (*types.Plugin, error) {
					return nil, tc.inspectErr
				},
				pluginRemoveFn: func(context.Context, string, bool) error { return tc.removeErr },
			}))

			req := httptest.NewRequest("DELETE", "/plugins/plug1", nil)
			req.Header.Set("If-Match", `"whatever"`)

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Errorf("DELETE /plugins/plug1 = %d, want %d", rec.Code, tc.wantStatus)
			}
		})
	}
}

// newSeededTestRouter builds a router over the shared write fixture. Callers
// pass options to vary one thing about it — the operations level, say — so a
// test that needs a differently configured server does not need a second
// fixture to disagree with this one.
func newSeededTestRouter(t testing.TB, opts ...testHandlersOption) http.Handler {
	t.Helper()

	return newSeededTestRouterWithConfig(t, nil, opts...)
}

// newSeededTestRouterWithConfig is newSeededTestRouter over a router the caller
// also configures — the token arm of the tier sweep needs both.
func newSeededTestRouterWithConfig(
	t testing.TB,
	routerOpts []routerOption,
	opts ...testHandlersOption,
) http.Handler {
	t.Helper()

	stackLabels := map[string]string{"com.docker.stack.namespace": seededStack}

	c := cache.New(nil)
	c.SetService(seededService())
	seedAnnotation(c, "web")
	c.SetNode(swarm.Node{
		ID:      "node1",
		Version: swarm.Version{Index: 3},
		Spec: swarm.NodeSpec{
			Role:         swarm.NodeRoleManager,
			Availability: swarm.NodeAvailabilityActive,
			Annotations:  swarm.Annotations{Labels: map[string]string{"zone": "eu-west"}},
		},
		Description:   swarm.NodeDescription{Hostname: "worker-1"},
		ManagerStatus: &swarm.ManagerStatus{Leader: true},
	})
	c.SetTask(swarm.Task{
		ID:        "task1",
		ServiceID: "svc1",
		NodeID:    "node1",
		Slot:      1,
		Status:    swarm.TaskStatus{State: swarm.TaskStateRunning},
	})
	c.SetConfig(swarm.Config{
		ID: "cfg1",
		Spec: swarm.ConfigSpec{
			Annotations: swarm.Annotations{Name: "app-config", Labels: stackLabels},
		},
	})
	c.SetSecret(swarm.Secret{
		ID: "sec1",
		Spec: swarm.SecretSpec{
			Annotations: swarm.Annotations{Name: "app-secret", Labels: stackLabels},
			Data:        []byte("hunter2"),
		},
	})
	c.SetNetwork(network.Summary{
		ID:     "net1",
		Name:   "app-net",
		Driver: "overlay",
		Labels: stackLabels,
	})
	c.SetVolume(volume.Volume{
		Name:      "vol1",
		Driver:    "local",
		CreatedAt: "2026-01-01T00:00:00Z",
		Labels:    stackLabels,
	})

	plugins := &mockPluginClient{
		pluginInspectFn: func(_ context.Context, name string) (*types.Plugin, error) {
			return &types.Plugin{ID: "plugid", Name: name, Enabled: true}, nil
		},
		pluginRemoveFn: func(context.Context, string, bool) error { return nil },
	}

	return newTestRouterWithConfig(
		t,
		routerOpts,
		append([]testHandlersOption{
			withCache(c),
			withWriteClient(seededWriteClient()),
			withPluginClient(plugins),
			// The two log routes reach their streamer as soon as the service
			// or task resolves, and a nil one panics there.
			withDockerClient(&mockLogStreamer{}),
			withExec(specExecDeps(t)),
		}, opts...)...,
	)
}

// patchRoutes are the PATCH routes that refuse a media type, walked so a new one
// can't go unchecked. fill names the resource in a route's path.
func patchRoutes(t *testing.T, fill func(resource string) string) map[string]tieredRoute {
	t.Helper()

	routes := map[string]tieredRoute{}
	for _, route := range routeTable().tiered {
		if route.method != http.MethodPatch || route.path == "/plugins/{name}/settings" {
			continue
		}
		resource, _, _ := strings.Cut(strings.TrimPrefix(route.path, "/"), "/")
		routes[strings.Replace(route.path, "{id}", fill(resource), 1)] = route
	}

	return routes
}

func patchRefusal(router http.Handler, path, contentType string) *httptest.ResponseRecorder {
	headers := map[string]string{"If-Match": `"bogus-etag"`}
	if contentType != "" {
		headers["Content-Type"] = contentType
	}

	return serve(router, http.MethodPatch, path, `{}`, headers)
}

// A media type is refused from the headers alone, so the 415 wins over a failed
// precondition. Every type a route declares must also be one its handler takes.
func TestAnUnsupportedMediaTypeBeatsAFailedPrecondition(t *testing.T) {
	spec.Satisfies(t, "http/rfc9110/preconditions-are-ignored-when-the-answer-is-not-2xx")

	seeded := map[string]string{
		"annotations": seededAnnotationID, "configs": "cfg1", "nodes": "node1",
		"secrets": "sec1", "services": "svc1",
	}
	router := newSeededTestRouter(t)
	for path, route := range patchRoutes(t, func(resource string) string { return seeded[resource] }) {
		t.Run(path, func(t *testing.T) {
			refused := []string{"text/plain", "application/json", ""}
			if route.acceptPatch == AcceptMergePatch {
				refused = append(refused, "application/json-patch+json")
			}
			for _, contentType := range refused {
				rec := patchRefusal(router, path, contentType)
				if rec.Code != http.StatusUnsupportedMediaType {
					t.Errorf("Content-Type %q: %d %s, want 415", contentType, rec.Code, rec.Body)
				}
			}

			// With no precondition the handler runs, so its own media type
			// check sees each declared type; the truncated body changes nothing.
			for contentType := range strings.SplitSeq(route.acceptPatch, ", ") {
				rec := serve(router, http.MethodPatch, path, `{`,
					map[string]string{"Content-Type": contentType})
				if rec.Code == http.StatusUnsupportedMediaType {
					t.Errorf("declared %q, but the handler refused it: %s", contentType, rec.Body)
				}
			}
		})
	}
}

func TestAMissingResourceBeatsAnUnsupportedMediaType(t *testing.T) {
	spec.Satisfies(t, "http/rfc9110/preconditions-are-ignored-when-the-answer-is-not-2xx")

	router := newSeededTestRouter(t)
	for path := range patchRoutes(t, func(string) string { return "999999" }) {
		if strings.HasPrefix(path, "/swarm/") {
			continue
		}
		t.Run(path, func(t *testing.T) {
			if rec := patchRefusal(router, path, "text/plain"); rec.Code != http.StatusNotFound {
				t.Errorf("%d %s, want 404", rec.Code, rec.Body)
			}
		})
	}
}

// Body validation is content processing, which comes after the preconditions.
// One path for each way a patch body is parsed.
func TestAFailedPreconditionBeatsAnInvalidBody(t *testing.T) {
	spec.Satisfies(t, "http/rfc9110/preconditions-are-evaluated-before-the-action")

	router := newSeededTestRouter(t)
	for _, path := range []string{
		"/services/svc1/env", "/services/svc1/resources", "/services/svc1/ports",
		"/annotations/" + seededAnnotationID, "/swarm/orchestration",
	} {
		t.Run(path, func(t *testing.T) {
			rec := serve(router, http.MethodPatch, path, `{`, map[string]string{
				"Content-Type": AcceptMergePatch, "If-Match": `"bogus-etag"`,
			})
			if rec.Code != http.StatusPreconditionFailed {
				t.Errorf("status = %d, want 412", rec.Code)
			}
		})
	}
}

// A PATCH that refuses no media type has nothing to excuse its preconditions.
func TestAPatchThatRefusesNoMediaTypeKeepsItsPreconditions(t *testing.T) {
	spec.Satisfies(t, "http/rfc9110/preconditions-are-ignored-when-the-answer-is-not-2xx")

	configured := 0
	router := newSeededTestRouter(t, withPluginClient(&mockPluginClient{
		pluginInspectFn: func(context.Context, string) (*types.Plugin, error) {
			return &types.Plugin{Name: "vieux/sshfs"}, nil
		},
		pluginConfigureFn: func(context.Context, string, []string) error {
			configured++
			return nil
		},
	}))

	req := httptest.NewRequest(
		http.MethodPatch, "/plugins/vieux%2Fsshfs/settings", strings.NewReader(`{"args":[]}`),
	)
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("If-Match", `"bogus-etag"`)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusPreconditionFailed || configured != 0 {
		t.Errorf("status = %d after %d writes, want 412 after none", rec.Code, configured)
	}
}

// RFC 9110 §13.2.1: a precondition is ignored when the answer without it
// would be neither 2xx nor 412. A write against a resource that is gone
// answers 404, and carrying If-Match must not turn that into a 412 — the
// client's validator is not the problem, the missing resource is.
func TestAPreconditionDoesNotMaskAMissingResource(t *testing.T) {
	spec.Satisfies(t, "http/rfc9110/preconditions-are-ignored-when-the-answer-is-not-2xx")

	router := newTestRouterWithCache(t, cache.New(nil))

	answer := func(t *testing.T, ifMatch string) int {
		t.Helper()

		req := httptest.NewRequest(
			http.MethodPatch, "/services/gone/env", strings.NewReader(`{"A":"2"}`),
		)
		req.Header.Set("Content-Type", AcceptMergePatch)
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		return rec.Code
	}

	unconditional := answer(t, "")
	if unconditional != http.StatusNotFound {
		t.Fatalf("without a precondition the answer is %d, not 404; this test proves nothing",
			unconditional)
	}

	// Both spellings: a specific validator, and the wildcard, which §13.1.1
	// makes false precisely when there is no current representation.
	for _, ifMatch := range []string{`"whatever"`, "*"} {
		if got := answer(t, ifMatch); got != unconditional {
			t.Errorf("If-Match %s: status = %d, want %d — the precondition was evaluated",
				ifMatch, got, unconditional)
		}
	}
}

// A write whose path serves no GET has no representation for If-Match to name,
// so every If-Match is false there; only a missing resource still answers 404.
func TestIfMatchOnAWriteWithNoRepresentation(t *testing.T) {
	spec.Satisfies(t,
		"http/rfc9110/if-match-is-evaluated-before-the-method",
		"http/rfc9110/a-false-if-match-stops-the-method",
		"http/rfc9110/preconditions-are-ignored-when-the-answer-is-not-2xx",
	)

	scaled := 0
	c := cache.New(nil)
	c.SetService(swarm.Service{
		ID: "svc1",
		Spec: swarm.ServiceSpec{
			Annotations: swarm.Annotations{Name: "web"},
			Mode:        swarm.ServiceMode{Replicated: &swarm.ReplicatedService{}},
		},
	})
	router := newTestRouterWithCache(t, c, withWriteClient(&mockWriteClient{
		scaleServiceFn: func(_ context.Context, id string, _ uint64) (swarm.Service, error) {
			scaled++
			svc, _ := c.GetService(id)

			return svc, nil
		},
	}))

	scale := func(t *testing.T, id, ifMatch string) int {
		t.Helper()

		req := httptest.NewRequest(
			http.MethodPut, "/services/"+id+"/scale", strings.NewReader(`{"replicas":2}`),
		)
		req.Header.Set("Content-Type", "application/json")
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		return rec.Code
	}

	for _, ifMatch := range []string{`"whatever"`, "*"} {
		if got := scale(t, "svc1", ifMatch); got != http.StatusPreconditionFailed {
			t.Errorf("If-Match %s: status = %d, want 412", ifMatch, got)
		}
	}
	if scaled != 0 {
		t.Fatalf("a refused precondition still scaled the service %d times", scaled)
	}

	if got := scale(t, "gone", "*"); got != http.StatusNotFound {
		t.Errorf("missing service with If-Match: status = %d, want 404", got)
	}
	if got := scale(t, "svc1", ""); got != http.StatusOK || scaled != 1 {
		t.Errorf("without If-Match: status = %d after %d scales, want 200 after 1", got, scaled)
	}
}
