//go:build e2e

package e2e_test

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/swarm"

	"github.com/radiergummi/cetacean/internal/cluster"
	"github.com/radiergummi/cetacean/test/e2e/fixtures"
	"github.com/radiergummi/cetacean/test/e2e/harness"
	"github.com/radiergummi/cetacean/test/e2e/sut"
)

// This file drives `?query=`, the AIP-160 filter every list endpoint accepts,
// against a real cluster on port 19031. queryCases and the served field list
// are held together both ways: every field of every list must be driven, and a
// case may drive nothing the list does not have.

const (
	queryPort = 19031

	queryPublishedPort = 18080
	queryTargetPort    = 8080

	queryUpdateTimeout = time.Minute
	queryPollEvery     = 500 * time.Millisecond

	// The crash-looping fixture starts tasks between two reads of one list.
	queryAgreementTries = 10
)

// queryFixtures adds a stack whose one service publishes a port and labels its
// containers, neither of which the shared baseline does.
type queryFixtures struct {
	filterFixtures

	stack    string
	edge     string // the service's name
	edgeID   string
	edgeTask string
}

func startQueryLane(t *testing.T) (*sut.Process, queryFixtures) {
	t.Helper()

	env := harness.Up(t)
	env.SwarmInit(t)
	fixtures.DeployBaseline(t, env)

	stack := fixtures.DeployStack(t, env, "query", []fixtures.ServiceSpec{{
		Name: "edge", Replicas: 1, Command: []string{"sleep infinity"},
	}})
	fx := queryFixtures{stack: stack, edge: stack + "_edge"}

	service, _, err := env.Docker.ServiceInspectWithRaw(
		t.Context(), fx.edge, swarm.ServiceInspectOptions{},
	)
	if err != nil {
		t.Fatalf("inspect %s: %v", fx.edge, err)
	}

	fx.edgeID = service.ID
	service.Spec.TaskTemplate.ContainerSpec.Labels = map[string]string{
		cluster.StackNamespaceLabel: stack,
		"tier":                      "front",
	}
	service.Spec.EndpointSpec = &swarm.EndpointSpec{Ports: []swarm.PortConfig{{
		Protocol:      swarm.PortConfigProtocolTCP,
		PublishMode:   swarm.PortConfigPublishModeHost,
		PublishedPort: queryPublishedPort,
		TargetPort:    queryTargetPort,
	}}}

	if _, err := env.Docker.ServiceUpdate(
		t.Context(), service.ID, service.Version, service.Spec, swarm.ServiceUpdateOptions{},
	); err != nil {
		t.Fatalf("update %s: %v", fx.edge, err)
	}

	proc := sut.Start(t, sut.Config{
		Port:       queryPort,
		DockerHost: env.DockerHost,
		Env:        map[string]string{"CETACEAN_AUTH_MODE": "none"},
	})

	fx.filterFixtures = resolveFilterFixtures(t, proc)

	deadline := time.Now().Add(queryUpdateTimeout)
	for fx.edgeTask == "" || len(queryNames(t, proc, "/ports", "service:"+fx.edge)) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not run its updated spec within %s", fx.edge, queryUpdateTimeout)
		}

		time.Sleep(queryPollEvery)

		running := queryNames(t, proc, "/tasks", "state:running stack:"+stack)
		if len(running) > 0 {
			fx.edgeTask = running[0]
		}
	}

	return proc, fx
}

// ─── the case table ─────────────────────────────────────────────────────

// queryCase drives one field: match must select the named fixture, and miss, a
// query over the same field, must not. Judging presence rather than a count
// keeps the crash-looping fixture's churn out of the outcome.
type queryCase struct {
	field, path       string
	want, match, miss func(queryFixtures) string
}

func text(s string) func(queryFixtures) string {
	return func(queryFixtures) string { return s }
}

func queryf(format string, args ...func(queryFixtures) string) func(queryFixtures) string {
	return func(fx queryFixtures) string {
		values := make([]any, len(args))
		for i, arg := range args {
			values[i] = arg(fx)
		}

		return fmt.Sprintf(format, values...)
	}
}

func nodeID(fx queryFixtures) string   { return fx.nodeID }
func hostname(fx queryFixtures) string { return fx.nodeHostname }
func webTask(fx queryFixtures) string  { return fx.taskID }
func edgeTask(fx queryFixtures) string { return fx.edgeTask }
func edge(fx queryFixtures) string     { return fx.edge }
func stack(fx queryFixtures) string    { return fx.stack }
func webID(fx queryFixtures) string    { return fx.webID }
func webImage(fx queryFixtures) string { return fx.webImage }

var queryCases = []queryCase{
	{"id", "/nodes", hostname, queryf("id = %s", nodeID), text("id = nope")},
	{"name", "/nodes", hostname, queryf("name = %q", hostname), text("name = not-a-host")},
	{"state", "/nodes", hostname, text("state:ready"), text("state:down")},
	{"role", "/nodes", hostname, text("role:manager"), text("role:worker")},
	{"availability", "/nodes", hostname, text("availability:active"), text("availability:drain")},
	{"label", "/nodes", hostname, text("-label:no.such.label"), text("label:no.such.label")},

	{"id", "/services", text("shop_web"), queryf("id = %s", webID), text("id = nope")},
	{"name", "/services", text("shop_web"), text("name:web"), text("name:lonely")},
	{
		"image", "/services", text("shop_web"),
		queryf("image = %q", webImage), text(`image:"nginx:latest"`),
	},
	{"mode", "/services", text("shop_web"), text("mode:replicated"), text("mode:global")},
	{"stack", "/services", text("shop_web"), text("stack = shop"), text("stack = platform")},
	{"state", "/services", text("shop_web"), text("state:running"), text("state:failed")},
	{
		"label", "/services", text("shop_web"),
		text("label.traefik.enable = true"), text("label.traefik.enable = false"),
	},

	{"id", "/tasks", webTask, queryf("id = %s", webTask), text("id = nope")},
	{"name", "/tasks", webTask, text("name:shop_web"), text("name:shop_lonely")},
	{"state", "/tasks", webTask, text("state:running"), text("state:failed")},
	{
		"desired_state", "/tasks", webTask,
		text("desired_state:running"), text("desired_state:shutdown"),
	},
	{
		"image", "/tasks", webTask,
		queryf("image = %q state:running", webImage), text(`image = "nginx:latest"`),
	},
	{
		"exit_code", "/tasks", webTask,
		text("exit_code=0 state:running"), text("exit_code>0"),
	},
	{"error", "/tasks", webTask, text("-error:* state:running"), text("error:*")},
	{
		"service",
		"/tasks",
		webTask,
		text("service = shop_web state:running"),
		text("service:lonely"),
	},
	{"node", "/tasks", webTask, queryf("node = %q state:running", hostname), text("node = nope")},
	{"slot", "/tasks", webTask, text("slot<=2 state:running"), text("slot>2")},
	{"stack", "/tasks", edgeTask, queryf("stack = %s", stack), text("stack = shop")},
	{"label", "/tasks", edgeTask, text("label.tier = front"), text("label.tier = back")},
	{"active", "/tasks", webTask, text("active:true state:running"), text("active:false")},

	{"name", "/stacks", text("shop"), text("name = shop"), text("name = platform")},
	{"services", "/stacks", text("shop"), text("services>1"), text("services>10")},
	{"configs", "/stacks", text("shop"), text("configs=1"), text("configs=0")},
	{"secrets", "/stacks", text("shop"), text("secrets=1"), text("secrets=0")},
	{"networks", "/stacks", text("shop"), text("networks=1"), text("networks=0")},
	{"volumes", "/stacks", text("shop"), text("volumes=1"), text("volumes=0")},

	{
		"id", "/configs", text(fixtures.OrphanConfig),
		func(fx queryFixtures) string { return "id = " + fx.configID }, text("id = nope"),
	},
	{"name", "/configs", text("shop-config"), text("name:shop"), text("name:orphan")},
	{"stack", "/configs", text("shop-config"), text("stack:shop"), text("stack:platform")},
	{
		"label", "/configs", text("shop-config"),
		text("label:com.docker.stack.namespace"), text("-label:com.docker.stack.namespace"),
	},
	{
		"created",
		"/configs",
		text("shop-config"),
		text("created>2020-01-01"),
		text("created<2020-01-01"),
	},
	{
		"updated",
		"/configs",
		text("shop-config"),
		text("updated>2020-01-01"),
		text("updated<2020-01-01"),
	},

	{
		"id", "/secrets", text(fixtures.OrphanSecret),
		func(fx queryFixtures) string { return "id = " + fx.secretID }, text("id = nope"),
	},
	{"name", "/secrets", text("shop-secret"), text("name:shop"), text("name:orphan")},
	{"stack", "/secrets", text("shop-secret"), text("stack:shop"), text("stack:platform")},
	{
		"label", "/secrets", text("shop-secret"),
		text("label:com.docker.stack.namespace"), text("-label:com.docker.stack.namespace"),
	},
	{
		"created",
		"/secrets",
		text("shop-secret"),
		text("created>2020-01-01"),
		text("created<2020-01-01"),
	},
	{
		"updated",
		"/secrets",
		text("shop-secret"),
		text("updated>2020-01-01"),
		text("updated<2020-01-01"),
	},

	{
		"id", "/networks", text("shop-net"),
		func(fx queryFixtures) string { return "id = " + fx.shopNetID }, text("id = nope"),
	},
	{"name", "/networks", text("shop-net"), text("name:shop"), text("name:orphan")},
	{"driver", "/networks", text("shop-net"), text("driver:overlay"), text("driver:bridge")},
	{"scope", "/networks", text("shop-net"), text("scope:swarm"), text("scope:local")},
	{"stack", "/networks", text("shop-net"), text("stack:shop"), text("stack:platform")},
	{
		"label", "/networks", text("shop-net"),
		text("label.com.docker.stack.namespace = shop"),
		text("label.com.docker.stack.namespace = platform"),
	},

	{"name", "/volumes", text(fixtures.UsedVolume), text("name:shop"), text("name:orphan")},
	{"driver", "/volumes", text(fixtures.UsedVolume), text("driver:local"), text("driver:nfs")},
	{"scope", "/volumes", text(fixtures.UsedVolume), text("scope:local"), text("scope:global")},
	{"stack", "/volumes", text(fixtures.UsedVolume), text("stack:shop"), text("stack:platform")},
	{
		"label", "/volumes", text(fixtures.UsedVolume),
		text("label:com.docker.stack.namespace"), text("-label:com.docker.stack.namespace"),
	},

	{"published", "/ports", edge, text("published=18080"), text("published<18080")},
	{"target", "/ports", edge, text("target=8080"), text("target>8080")},
	{"protocol", "/ports", edge, text("protocol:tcp"), text("protocol:udp")},
	{"mode", "/ports", edge, text("mode:host"), text("mode:ingress")},
	{"service", "/ports", edge, queryf("service = %s", edge), text("service:shop_web")},
	{"stack", "/ports", edge, queryf("stack = %s", stack), text("stack = shop")},
	{"nodes", "/ports", edge, text("nodes=1"), text("nodes=0")},
}

// checkQueryCases reports a field no case drives, and a case driving a field
// or a list the catalog does not have.
func checkQueryCases(t *testing.T, catalog []cluster.CollectionFields) {
	t.Helper()

	fields := map[string]bool{}

	for _, collection := range catalog {
		for _, field := range collection.Fields {
			fields[collection.Path+" "+field.Name] = false
		}
	}

	for _, c := range queryCases {
		if _, ok := fields[c.path+" "+c.field]; !ok {
			t.Errorf("a case drives %q on %s, which has no such field", c.field, c.path)
		}

		fields[c.path+" "+c.field] = true
	}

	for name, driven := range fields {
		if !driven {
			t.Errorf("no case drives %s", name)
		}
	}
}

// ─── the tests ──────────────────────────────────────────────────────────

// TestEveryQueryFieldIsDriven is the gate, and needs no cluster.
func TestEveryQueryFieldIsDriven(t *testing.T) {
	checkQueryCases(t, cluster.FieldCatalog())
}

func TestQueryDrivesEveryField(t *testing.T) {
	proc, fx := startQueryLane(t)

	var served struct {
		Items []cluster.CollectionFields `json:"items"`
	}

	body := queryGet(t, proc, "/api/filters", "", http.StatusOK, nil)
	if err := json.Unmarshal(body.body, &served); err != nil {
		t.Fatalf("decode /api/filters: %v", err)
	}

	checkQueryCases(t, served.Items)

	for _, c := range queryCases {
		t.Run(strings.TrimPrefix(c.path, "/")+"/"+c.field, func(t *testing.T) {
			want, match, miss := c.want(fx), c.match(fx), c.miss(fx)

			if got := queryNames(t, proc, c.path, match); !slices.Contains(got, want) {
				t.Errorf("GET %s?query=%s: %q is not in %v", c.path, match, want, got)
			}

			if got := queryNames(t, proc, c.path, miss); slices.Contains(got, want) {
				t.Errorf("GET %s?query=%s: %q is in the result and must not be", c.path, miss, want)
			}
		})
	}
}

// TestQueryAgreesWithFilter translates filter's own cases, so moving from one
// parameter to the other changes no answer.
func TestQueryAgreesWithFilter(t *testing.T) {
	proc, fx := startQueryLane(t)
	translate := strings.NewReplacer("==", "=", "&&", "AND")

	for _, c := range filterCases {
		for _, expr := range []string{c.match(fx.filterFixtures), c.miss(fx.filterFixtures)} {
			var filtered, queried []string

			for range queryAgreementTries {
				filtered = filteredNames(t, proc, c.path, expr)
				queried = queryNames(t, proc, c.path, translate.Replace(expr))

				if slices.Equal(filtered, queried) {
					break
				}

				time.Sleep(queryPollEvery)
			}

			if !slices.Equal(filtered, queried) {
				t.Errorf("%s: filter=%s lists %v, query=%s lists %v",
					c.path, expr, filtered, translate.Replace(expr), queried)
			}
		}
	}
}

func TestQueryOverCSVAndRange(t *testing.T) {
	proc, _ := startQueryLane(t)

	const shop = "stack = shop"

	want := queryNames(t, proc, "/services", shop)
	if len(want) != 3 {
		t.Fatalf("the shop stack holds %v, want its three services", want)
	}

	export := queryGet(t, proc, "/services.csv", shop, http.StatusOK, nil)

	records, err := csv.NewReader(strings.NewReader(string(export.body))).ReadAll()
	if err != nil {
		t.Fatalf("read the CSV: %v", err)
	}

	var exported []string
	for _, record := range records[1:] {
		exported = append(exported, record[0])
	}

	slices.Sort(exported)

	if !slices.Equal(exported, want) {
		t.Errorf("the CSV holds %v, want %v", exported, want)
	}

	page := queryGet(t, proc, "/services", shop, http.StatusPartialContent, http.Header{
		"Range": {"items=0-0"},
	})
	if got := page.header.Get("Content-Range"); got != "items 0-0/3" {
		t.Errorf("Content-Range = %q, want the filtered total, items 0-0/3", got)
	}
}

// ─── plumbing ───────────────────────────────────────────────────────────

type queryResponse struct {
	header http.Header
	body   []byte
}

func queryGet(
	t *testing.T,
	proc *sut.Process,
	path, input string,
	status int,
	header http.Header,
) queryResponse {
	t.Helper()

	target := proc.BaseURL + path
	if input != "" {
		target += "?limit=200&query=" + url.QueryEscape(input)
	}

	// A page named in the query string takes precedence over a Range.
	if header.Get("Range") != "" {
		target = strings.Replace(target, "limit=200&", "", 1)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Accept", "application/json")

	maps.Copy(req.Header, header)

	resp, err := proc.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", target, err)
	}

	if resp.StatusCode != status {
		t.Fatalf("GET %s: status = %d, want %d\n%s", target, resp.StatusCode, status, body)
	}

	return queryResponse{header: resp.Header, body: body}
}

func queryNames(t *testing.T, proc *sut.Process, path, input string) []string {
	t.Helper()

	var list filterCollectionResponse

	response := queryGet(t, proc, path, input, http.StatusOK, nil)
	if err := json.Unmarshal(response.body, &list); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}

	return itemNames(path, list.Items)
}

func filteredNames(t *testing.T, proc *sut.Process, path, expr string) []string {
	t.Helper()

	return itemNames(path, filterItems(t, proc, path, expr))
}

func itemNames(path string, items []map[string]any) []string {
	names := make([]string, 0, len(items))

	for _, item := range items {
		if path == "/ports" {
			names = append(names, stringAt(item, "ServiceName"))
		} else {
			names = append(names, filterItemName(path, item))
		}
	}

	slices.Sort(names)

	return names
}
