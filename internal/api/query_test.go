package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/swarm"
	"github.com/docker/docker/api/types/volume"

	"github.com/radiergummi/cetacean/internal/acl"
	"github.com/radiergummi/cetacean/internal/auth"
	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/cluster"
	"github.com/radiergummi/cetacean/internal/query"
)

// queryCache holds a kept and a dropped item of every listed type.
func queryCache() *cache.Cache {
	c := cache.New(nil)
	shop := map[string]string{cluster.StackNamespaceLabel: "shop"}
	one := uint64(1)

	c.SetNode(swarm.Node{
		ID: "node-a", Description: swarm.NodeDescription{Hostname: "worker"},
		Spec: swarm.NodeSpec{Role: swarm.NodeRoleWorker},
	})
	c.SetNode(swarm.Node{
		ID: "node-b", Description: swarm.NodeDescription{Hostname: "boss"},
		Spec: swarm.NodeSpec{Role: swarm.NodeRoleManager},
	})

	for name, labels := range map[string]map[string]string{"web": shop, "api": nil} {
		c.SetService(swarm.Service{
			ID: "service-" + name,
			Spec: swarm.ServiceSpec{
				Annotations: swarm.Annotations{Name: name, Labels: labels},
				Mode: swarm.ServiceMode{
					Replicated: &swarm.ReplicatedService{Replicas: &one},
				},
			},
			Endpoint: swarm.Endpoint{Ports: []swarm.PortConfig{{
				PublishedPort: uint32(80 + len(labels)),
				TargetPort:    80,
				Protocol:      swarm.PortConfigProtocolTCP,
				PublishMode:   swarm.PortConfigPublishModeIngress,
			}}},
		})
		c.SetConfig(swarm.Config{
			ID:   "config-" + name,
			Spec: swarm.ConfigSpec{Annotations: swarm.Annotations{Name: name, Labels: labels}},
		})
		c.SetSecret(swarm.Secret{
			ID:   "secret-" + name,
			Spec: swarm.SecretSpec{Annotations: swarm.Annotations{Name: name, Labels: labels}},
		})
		c.SetNetwork(network.Summary{ID: "network-" + name, Name: name, Labels: labels})
		c.SetVolume(volume.Volume{Name: name, Labels: labels})
	}

	c.SetService(swarm.Service{ID: "service-blog", Spec: swarm.ServiceSpec{
		Annotations: swarm.Annotations{
			Name: "blog", Labels: map[string]string{cluster.StackNamespaceLabel: "blog"},
		},
	}})

	task := func(id, service string, state swarm.TaskState, exit int) {
		c.SetTask(swarm.Task{
			ID: id, ServiceID: "service-" + service, Slot: 1, DesiredState: swarm.TaskStateRunning,
			Status: swarm.TaskStatus{
				State: state, ContainerStatus: &swarm.ContainerStatus{ExitCode: exit},
			},
		})
	}
	task("task-ok", "web", swarm.TaskStateRunning, 0)
	task("task-failed", "web", swarm.TaskStateFailed, 1)
	task("task-clean", "web", swarm.TaskStateFailed, 0)
	task("task-api", "api", swarm.TaskStateFailed, 1)

	return c
}

func getQuery(
	t *testing.T,
	h http.Handler,
	path string,
	params ...string,
) *httptest.ResponseRecorder {
	t.Helper()

	values := url.Values{}
	for pair := range slices.Chunk(params, 2) {
		values.Add(pair[0], pair[1])
	}

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path+"?"+values.Encode(), nil)
	r.Header.Set("Accept", "application/json")

	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	return w
}

// listed returns the last segment of each item's @id, sorted, and the total.
func listed(t *testing.T, w *httptest.ResponseRecorder) (string, int) {
	t.Helper()

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}

	var body struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}

	ids := make([]string, 0, len(body.Items))

	for _, item := range body.Items {
		id := fmt.Sprint(item["@id"])
		ids = append(ids, id[strings.LastIndex(id, "/")+1:])
	}

	slices.Sort(ids)

	return strings.Join(ids, " "), body.Total
}

func TestQueryFiltersEveryList(t *testing.T) {
	router := newTestRouterWithCache(t, queryCache())

	for _, tt := range []struct {
		path, query, want string
	}{
		{"/nodes", "role:manager", "node-b"},
		{"/services", "stack:shop", "service-web"},
		{"/tasks", "state:failed service:web", "task-clean task-failed"},
		{"/stacks", "name:shop services>0", "shop"},
		{"/configs", "stack:shop", "config-web"},
		{"/secrets", "-stack:shop", "secret-api"},
		{"/networks", "web", "network-web"},
		{"/volumes", "label:com.docker.stack.namespace", "web"},
		{"/ports", "published=81", "service-web#port-81-tcp-80"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			all, _ := listed(t, getQuery(t, router, tt.path))
			got, total := listed(t, getQuery(t, router, tt.path, "query", tt.query))

			if got != tt.want || total != len(strings.Fields(tt.want)) {
				t.Errorf("%s lists %q of %d, want %q", tt.query, got, total, tt.want)
			}

			if got == all {
				t.Errorf("%s drops nothing, so it proves nothing", tt.query)
			}
		})
	}
}

func TestQueryAsCSV(t *testing.T) {
	w := getQuery(t, newTestRouterWithCache(t, queryCache()), "/tasks.csv", "query", "state:failed")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}

	records, err := csv.NewReader(strings.NewReader(w.Body.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}

	if len(records) != 4 {
		t.Errorf("%d records, want a header and the three failed tasks:\n%s", len(records), w.Body)
	}

	if strings.Contains(w.Body.String(), "task-ok") {
		t.Error("the running task is in the export")
	}
}

func TestQueryRefusals(t *testing.T) {
	router := newTestRouterWithCache(t, queryCache())

	type problem struct {
		Type      string `json:"type"`
		Detail    string `json:"detail"`
		Parameter string `json:"parameter"`
		Offset    *int   `json:"offset"`
		Length    int    `json:"length"`
	}

	for _, tt := range []struct {
		name   string
		params []string
		code   string
		detail string
		offset int // -1 when the problem names none
		length int
	}{
		{"unknown field", []string{"query", "staet:failed"}, "FLT002", `did you mean "state"`, 0, 5},
		{"bad value", []string{"query", "state:bogus"}, "FLT002", "bogus", 6, 5},
		{"syntax", []string{"query", "ü ("}, "FLT002", "", 3, 0},
		{"too long", []string{"query", strings.Repeat("a", 1001)}, "FLT001", "1000", 1000, 1},
		{"too many", []string{"query", strings.Repeat("a ", 51)}, "FLT001", "50", 100, 1},
		{
			"given twice",
			[]string{"query", "a", "query", "b"},
			"FLT002", "query given more than once", -1, 0,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := getQuery(t, router, "/tasks", tt.params...)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d: %s", w.Code, w.Body)
			}

			var got problem
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}

			if !strings.HasSuffix(got.Type, "/"+tt.code) ||
				!strings.Contains(got.Detail, tt.detail) {
				t.Errorf("type %q, detail %q; want %s and %q",
					got.Type, got.Detail, tt.code, tt.detail)
			}

			if got.Parameter != "query" {
				t.Errorf("parameter = %q", got.Parameter)
			}

			switch {
			case tt.offset < 0 && got.Offset != nil:
				t.Errorf("offset = %d, want none", *got.Offset)
			case tt.offset >= 0 && (got.Offset == nil || *got.Offset != tt.offset):
				t.Errorf("offset = %v, want %d", got.Offset, tt.offset)
			}

			if got.Length != tt.length {
				t.Errorf("length = %d, want %d", got.Length, tt.length)
			}
		})
	}
}

func TestQueryEmptyListsEverything(t *testing.T) {
	router := newTestRouterWithCache(t, queryCache())
	want, _ := listed(t, getQuery(t, router, "/tasks"))

	for _, empty := range []string{"", "  "} {
		if got, _ := listed(t, getQuery(t, router, "/tasks", "query", empty)); got != want {
			t.Errorf("query=%q lists %q, want %q", empty, got, want)
		}
	}
}

func TestQueryRunsAfterTheACL(t *testing.T) {
	evaluator := acl.NewEvaluator()
	evaluator.SetPolicy(&acl.Policy{Grants: []acl.Grant{{
		Resources: []string{"service:web"}, Audience: []string{"*"}, Permissions: []string{"read"},
	}}})

	h := newTestHandlers(t, withCache(queryCache()), withACL(evaluator))

	for input, want := range map[string]string{
		"mode:replicated": "service-web",
		"name:api":        "", // the one the caller may not see
	} {
		r := httptest.NewRequestWithContext(
			auth.ContextWithIdentity(t.Context(), &auth.Identity{Subject: "someone"}),
			http.MethodGet, "/services?query="+input, nil,
		)
		w := httptest.NewRecorder()
		h.HandleListServices(w, r)

		if got, total := listed(t, w); got != want || total != len(strings.Fields(want)) {
			t.Errorf("%s lists %q of %d, want %q", input, got, total, want)
		}
	}
}

func TestQueryWithTheOldParameters(t *testing.T) {
	router := newTestRouterWithCache(t, queryCache())

	// Each of the three drops a service the other two keep.
	c := queryCache()
	for _, name := range []string{"web-one", "web-two", "web-three", "db"} {
		mode := swarm.ServiceMode{Replicated: &swarm.ReplicatedService{}}
		if name == "web-two" {
			mode = swarm.ServiceMode{Global: &swarm.GlobalService{}}
		}

		labels := map[string]string{"tier": "front"}
		if name == "web-three" {
			labels = nil
		}

		c.SetService(swarm.Service{ID: name, Spec: swarm.ServiceSpec{
			Annotations: swarm.Annotations{Name: name, Labels: labels}, Mode: mode,
		}})
	}

	got, _ := listed(t, getQuery(t, newTestRouterWithCache(t, c), "/services",
		"query", "label:tier", "filter", `mode == "replicated"`, "search", "web"))
	if got != "web-one" {
		t.Errorf("listed %q, want the intersection", got)
	}

	// The task list has no text search, and goes on ignoring the parameter.
	got, _ = listed(t, getQuery(t, router, "/tasks",
		"query", "state:failed", "filter", "exit_code > 0", "search", "web"))
	if got != "task-api task-failed" {
		t.Errorf("listed %q", got)
	}
}

func TestQueryBudget(t *testing.T) {
	c := cache.New(nil)
	for i := range 5000 {
		c.SetTask(swarm.Task{ID: fmt.Sprintf("task-%d", i)})
	}

	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()

	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/tasks?query=state:failed", nil)
	w := httptest.NewRecorder()
	newTestHandlers(t, withCache(c)).HandleListTasks(w, r)

	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "FLT004") {
		t.Errorf("status = %d, want 400 FLT004: %s", w.Code, w.Body)
	}
}

// The budget runs out partway, after the first look at the clock.
func TestQueryBudgetIsCheckedAlongTheWay(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	matched := 0
	set := query.NewSet(nil, query.Field[int]{
		Name: "n", Kind: query.Number,
		Get: func(n int) query.Value {
			matched++
			if matched == 10 {
				cancel()
			}

			return query.NumberValue(int64(n))
		},
	})

	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	w := httptest.NewRecorder()

	if _, ok := queryFilter(make([]int, 5000), "n=0", set, w, r); ok {
		t.Error("the filter ran to the end")
	}

	if matched > queryCheckInterval || !strings.Contains(w.Body.String(), "FLT004") {
		t.Errorf("stopped after %d items with %s", matched, w.Body)
	}
}

// Go drops a pair it cannot read, which would list everything instead.
func TestQueryRefusesAMalformedURL(t *testing.T) {
	router := newTestRouterWithCache(t, queryCache())

	for raw, want := range map[string]int{
		"query=state:bogus;x":            http.StatusBadRequest,
		"query=%zz":                      http.StatusBadRequest,
		"%71uery=state:failed%zz":        http.StatusBadRequest,
		"query=x&%71uery=%zz":            http.StatusBadRequest,
		"limit=5&query=staet:failed;":    http.StatusBadRequest,
		"query=error:%22a%3Bb%22":        http.StatusOK,
		"search=a;b&query=state:running": http.StatusOK, // search keeps its behaviour
		"filter=a;b":                     http.StatusOK,
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/tasks", nil)
		r.URL.RawQuery = raw
		r.Header.Set("Accept", "application/json")

		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)

		if w.Code != want {
			t.Errorf("%s: status = %d, want %d: %s", raw, w.Code, want, w.Body)
		}

		if want == http.StatusBadRequest && (!strings.Contains(w.Body.String(), "FLT002") ||
			!strings.Contains(w.Body.String(), "%3B")) {
			t.Errorf("%s: %s", raw, w.Body)
		}
	}
}

func TestListFeedTakesAnEmptyQuery(t *testing.T) {
	w := getQuery(t, newTestRouterWithCache(t, queryCache()), "/services.atom", "query", " ")
	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 as for a list: %s", w.Code, w.Body)
	}
}

func TestListFeedRefusesQuery(t *testing.T) {
	router := newTestRouterWithCache(t, queryCache())

	for _, path := range []string{"/services.atom", "/services.feed"} {
		w := getQuery(t, router, path, "query", "web")
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "API016") ||
			!strings.Contains(w.Body.String(), "feeds do not take query yet") {
			t.Errorf("%s: status = %d: %s", path, w.Code, w.Body)
		}
	}
}

// The CSV reads the query, and the list's feeds refuse it.
func TestQueryInTheAlternateLinks(t *testing.T) {
	w := getQuery(t, newTestRouterWithCache(t, queryCache()), "/services", "query", "stack:shop")

	for _, link := range w.Header().Values("Link") {
		if !strings.Contains(link, `rel="alternate"`) {
			continue
		}

		carries := strings.Contains(link, "query=")
		if want := strings.Contains(link, "text/csv"); carries != want {
			t.Errorf("carries the query: %v, want %v: %s", carries, want, link)
		}
	}
}
