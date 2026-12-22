package cluster_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/swarm"
	"github.com/docker/docker/api/types/volume"

	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/cluster"
	"github.com/radiergummi/cetacean/internal/filter"
	"github.com/radiergummi/cetacean/internal/query"
)

type fieldCase struct {
	query string
	want  string // the matching IDs, sorted and separated by spaces
}

func matching[T any](
	t *testing.T,
	set query.Set[T],
	items []T,
	id func(T) string,
	input string,
) string {
	t.Helper()

	predicate, err := query.Compile(input, set)
	if err != nil {
		t.Fatalf("%q: %v", input, err)
	}

	var ids []string

	for _, item := range items {
		if predicate.Match(item) {
			ids = append(ids, id(item))
		}
	}

	slices.Sort(ids)

	return strings.Join(ids, " ")
}

// driveFields checks every case, and that no field of set goes without one.
func driveFields[T any](
	t *testing.T,
	set query.Set[T],
	items []T,
	id func(T) string,
	cases ...fieldCase,
) {
	t.Helper()

	driven := map[string]bool{}

	for _, tt := range cases {
		end := strings.IndexAny(tt.query, ":.=<>! ")
		if end > 0 {
			driven[tt.query[:end]] = true
		}

		if got := matching(t, set, items, id, tt.query); got != tt.want {
			t.Errorf("%q matches %q, want %q", tt.query, got, tt.want)
		}
	}

	for _, field := range set.Info() {
		if !driven[field.Name] {
			t.Errorf("no case drives %q", field.Name)
		}

		if field.Description == "" || strings.Contains(field.Description, "\n") {
			t.Errorf("%q is described as %q, want one line", field.Name, field.Description)
		}
	}
}

func shopLabels() map[string]string {
	return map[string]string{cluster.StackNamespaceLabel: "shop", "tier": "front"}
}

func annotated(name string, labels map[string]string) swarm.Annotations {
	return swarm.Annotations{Name: name, Labels: labels}
}

func fieldServices() []swarm.Service {
	replicas := func(n uint64) swarm.ServiceMode {
		return swarm.ServiceMode{Replicated: &swarm.ReplicatedService{Replicas: &n}}
	}

	service := func(id, name, image string, mode swarm.ServiceMode) swarm.Service {
		return swarm.Service{ID: id, Spec: swarm.ServiceSpec{
			Annotations:  swarm.Annotations{Name: name},
			Mode:         mode,
			TaskTemplate: swarm.TaskSpec{ContainerSpec: &swarm.ContainerSpec{Image: image}},
		}}
	}

	web := service("s-web", "shop_web", "nginx:1.25", replicas(1))
	web.Spec.Labels = shopLabels()

	return []swarm.Service{
		web,
		service("s-api", "api", "acme/api:2", replicas(2)),
		service(
			"s-agent",
			"agent",
			"acme/agent:1",
			swarm.ServiceMode{Global: &swarm.GlobalService{}},
		),
	}
}

func fieldTasks() []swarm.Task {
	return []swarm.Task{
		{
			ID: "t-run", ServiceID: "s-web", NodeID: "n-one", Slot: 1,
			DesiredState: swarm.TaskStateRunning,
			Status: swarm.TaskStatus{
				State: swarm.TaskStateRunning,
				// Docker reports -1 mid-run; the field reads 0 until the task ends.
				ContainerStatus: &swarm.ContainerStatus{ExitCode: -1},
			},
			Spec: swarm.TaskSpec{ContainerSpec: &swarm.ContainerSpec{
				Image: "nginx:1.25", Labels: shopLabels(),
			}},
		},
		{
			ID: "t-fail", ServiceID: "s-api", NodeID: "n-two", Slot: 2,
			DesiredState: swarm.TaskStateShutdown,
			Status: swarm.TaskStatus{
				State:           swarm.TaskStateFailed,
				Err:             "task: non-zero exit (137)",
				ContainerStatus: &swarm.ContainerStatus{ExitCode: 137},
			},
			Spec: swarm.TaskSpec{ContainerSpec: &swarm.ContainerSpec{Image: "acme/api:2"}},
		},
		{
			// Still stopping: desired to be shut down, and not there yet.
			ID: "t-stop", ServiceID: "s-gone", Slot: 3,
			DesiredState: swarm.TaskStateShutdown,
			Status:       swarm.TaskStatus{State: swarm.TaskStateRunning},
		},
	}
}

func fieldNodes() []swarm.Node {
	node := func(
		id, host string, role swarm.NodeRole,
		availability swarm.NodeAvailability, state swarm.NodeState,
	) swarm.Node {
		return swarm.Node{
			ID:          id,
			Description: swarm.NodeDescription{Hostname: host},
			Spec:        swarm.NodeSpec{Role: role, Availability: availability},
			Status:      swarm.NodeStatus{State: state},
		}
	}

	one := node("n-one", "worker-1",
		swarm.NodeRoleWorker, swarm.NodeAvailabilityActive, swarm.NodeStateReady)
	one.Spec.Labels = map[string]string{"zone": "east"}

	return []swarm.Node{
		one,
		node("n-two", "boss",
			swarm.NodeRoleManager, swarm.NodeAvailabilityDrain, swarm.NodeStateDown),
	}
}

func fieldCache() *cache.Cache {
	c := newTestCache()

	for _, node := range fieldNodes() {
		c.SetNode(node)
	}

	for _, service := range fieldServices() {
		c.SetService(service)
	}

	for _, task := range fieldTasks() {
		c.SetTask(task)
	}

	return c
}

func TestEveryFieldIsDriven(t *testing.T) {
	c := fieldCache()

	early := swarm.Meta{
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
	}
	late := swarm.Meta{
		CreatedAt: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC),
	}

	// Configs and secrets take the same queries.
	versioned := []fieldCase{
		{"id:c-a", "c-a"},
		{"name:app", "c-a"},
		{"stack:shop", "c-a"},
		{"label.tier:front", "c-a"},
		{"created<2026-03-01", "c-a"},
		{"updated>2026-07-01", "c-b"},
		{"app", "c-a"},
	}

	t.Run("nodes", func(t *testing.T) {
		driveFields(t, cluster.NodeFields(), fieldNodes(),
			func(n swarm.Node) string { return n.ID },
			fieldCase{"id = n-one", "n-one"},
			fieldCase{"name:worker", "n-one"},
			fieldCase{"state:down", "n-two"},
			fieldCase{"role:manager", "n-two"},
			fieldCase{"availability:drain", "n-two"},
			fieldCase{"label.zone:east", "n-one"},
			fieldCase{"boss", "n-two"},
		)
	})

	t.Run("services", func(t *testing.T) {
		driveFields(t, cluster.ServiceFields(c), fieldServices(),
			func(s swarm.Service) string { return s.ID },
			fieldCase{"id:s-web", "s-web"},
			fieldCase{"name:shop", "s-web"},
			fieldCase{`image:"nginx:1.25"`, "s-web"},
			fieldCase{"mode:global", "s-agent"},
			fieldCase{"mode:replicated", "s-api s-web"},
			fieldCase{"stack:shop", "s-web"},
			fieldCase{"state:running", "s-web"},
			fieldCase{"state:failed", "s-api"},
			fieldCase{"state:pending", "s-agent"},
			fieldCase{"label:tier", "s-web"},
			fieldCase{"api", "s-api"},
			// A bare word matches as search does, segment by segment.
			fieldCase{"sho_we", "s-web"},
		)
	})

	t.Run("tasks", func(t *testing.T) {
		driveFields(t, cluster.TaskFields(c, nil), fieldTasks(),
			func(t swarm.Task) string { return t.ID },
			fieldCase{"id:t-run", "t-run"},
			fieldCase{"name:shop_web.1", "t-run"},
			fieldCase{"name = api.2", "t-fail"},
			fieldCase{"name:t-stop", "t-stop"},
			fieldCase{"state:failed", "t-fail"},
			fieldCase{"desired_state:shutdown", "t-fail t-stop"},
			fieldCase{"image:nginx", "t-run"},
			fieldCase{"exit_code!=0", "t-fail"},
			fieldCase{"error:exit", "t-fail"},
			fieldCase{"service:web", "t-run"},
			fieldCase{"service = s-gone", "t-stop"},
			fieldCase{"node = boss", "t-fail"},
			fieldCase{"node:n-one", "t-run"},
			fieldCase{"slot>=2", "t-fail t-stop"},
			fieldCase{"stack:shop", "t-run"},
			fieldCase{"label.tier = front", "t-run"},
			fieldCase{"active:true", "t-run t-stop"},
			fieldCase{"shop_web.1", "t-run"},
		)
	})

	t.Run("stacks", func(t *testing.T) {
		driveFields(t, cluster.StackFields(), []cache.Stack{
			{Name: "empty"},
			{
				Name: "shop", Services: []string{"a"}, Configs: []string{"a", "b"},
				Secrets: []string{"a", "b", "c"}, Networks: []string{"a", "b", "c", "d"},
				Volumes: []string{"a", "b", "c", "d", "e"},
			},
		},
			func(s cache.Stack) string { return s.Name },
			fieldCase{"name:shop", "shop"},
			fieldCase{"services=1", "shop"},
			fieldCase{"configs=2", "shop"},
			fieldCase{"secrets=3", "shop"},
			fieldCase{"networks=4", "shop"},
			fieldCase{"volumes=5", "shop"},
			fieldCase{"volumes=0", "empty"},
			fieldCase{"emp", "empty"},
		)
	})

	t.Run("configs", func(t *testing.T) {
		driveFields(t, cluster.ConfigFields(), []swarm.Config{
			{
				ID:   "c-a",
				Meta: early,
				Spec: swarm.ConfigSpec{Annotations: annotated("app", shopLabels())},
			},
			{ID: "c-b", Meta: late, Spec: swarm.ConfigSpec{Annotations: annotated("db", nil)}},
		}, func(c swarm.Config) string { return c.ID }, versioned...)
	})

	t.Run("secrets", func(t *testing.T) {
		driveFields(t, cluster.SecretFields(), []swarm.Secret{
			{
				ID:   "c-a",
				Meta: early,
				Spec: swarm.SecretSpec{Annotations: annotated("app", shopLabels())},
			},
			{ID: "c-b", Meta: late, Spec: swarm.SecretSpec{Annotations: annotated("db", nil)}},
		}, func(s swarm.Secret) string { return s.ID }, versioned...)
	})

	t.Run("networks", func(t *testing.T) {
		driveFields(t, cluster.NetworkFields(), []network.Summary{
			{ID: "o", Name: "shop_net", Driver: "overlay", Scope: "swarm", Labels: shopLabels()},
			{ID: "h", Name: "host", Driver: "host", Scope: "local"},
		},
			func(n network.Summary) string { return n.ID },
			fieldCase{"id = o", "o"},
			fieldCase{"name:shop", "o"},
			fieldCase{"driver:overlay", "o"},
			fieldCase{"scope:local", "h"},
			fieldCase{"stack = shop", "o"},
			fieldCase{"label:tier", "o"},
			fieldCase{"host", "h"},
		)
	})

	t.Run("volumes", func(t *testing.T) {
		driveFields(t, cluster.VolumeFields(), []volume.Volume{
			{Name: "shop_data", Driver: "local", Scope: "local", Labels: shopLabels()},
			{Name: "nfs", Driver: "nfs-plugin", Scope: "global"},
		},
			func(v volume.Volume) string { return v.Name },
			fieldCase{"name:data", "shop_data"},
			fieldCase{"driver:nfs", "nfs"},
			fieldCase{"scope:global", "nfs"},
			fieldCase{"stack:shop", "shop_data"},
			fieldCase{"label.tier:*", "shop_data"},
			fieldCase{"nfs", "nfs"},
		)
	})

	t.Run("ports", func(t *testing.T) {
		driveFields(t, cluster.PortFields(), []cache.PublishedPort{
			{
				PublishedPort: 443, TargetPort: 8443,
				Protocol:    swarm.PortConfigProtocolTCP,
				PublishMode: swarm.PortConfigPublishModeIngress,
				ServiceID:   "s-web", ServiceName: "shop_web", Stack: "shop",
			},
			{
				PublishedPort: 53, TargetPort: 53,
				Protocol:    swarm.PortConfigProtocolUDP,
				PublishMode: swarm.PortConfigPublishModeHost,
				ServiceID:   "s-dns", ServiceName: "dns", Nodes: []string{"n-one", "n-two"},
			},
		},
			func(p cache.PublishedPort) string { return p.ServiceName },
			fieldCase{"published<1024", "dns shop_web"},
			fieldCase{"target>1024", "shop_web"},
			fieldCase{"protocol:udp", "dns"},
			fieldCase{"mode:host", "dns"},
			fieldCase{"service:web", "shop_web"},
			fieldCase{"service = s-dns", "dns"},
			fieldCase{"stack:shop", "shop_web"},
			fieldCase{"nodes=2", "dns"},
			fieldCase{"dns", "dns"},
		)
	})
}

// A name filter= reads works in query= too, so moving over is a rewrite of the
// syntax and not of the vocabulary.
func TestFieldsMatchTheFilterEnvironments(t *testing.T) {
	info := map[string][]query.FieldInfo{}
	for _, entry := range cluster.FieldCatalog() {
		info[entry.Collection] = entry.Fields
	}

	for collection, env := range map[string]map[string]any{
		"nodes":    filter.NodeEnv(swarm.Node{}, nil),
		"services": filter.ServiceEnv(swarm.Service{}, nil),
		"tasks":    filter.TaskEnv(swarm.Task{}, nil),
		"stacks":   filter.StackEnv(cache.Stack{}, nil),
		"configs":  filter.ConfigEnv(swarm.Config{}, nil),
		"secrets":  filter.SecretEnv(swarm.Secret{}, nil),
		"networks": filter.NetworkEnv(network.Summary{}, nil),
		"volumes":  filter.VolumeEnv(volume.Volume{}, nil),
		"ports":    filter.PortEnv(cache.PublishedPort{}, nil),
	} {
		for name := range env {
			if !slices.ContainsFunc(info[collection], func(f query.FieldInfo) bool {
				return f.Name == name
			}) {
				t.Errorf("%s: filter reads %q and query does not", collection, name)
			}
		}
	}
}

func TestAnUnreadableParentIsNotNamed(t *testing.T) {
	deny := func(string) bool { return false }
	set := cluster.TaskFields(fieldCache(), deny)

	for input, want := range map[string]string{
		"service:web":        "",
		"service = shop_web": "",
		"name:shop_web":      "",
		"shop_web":           "",
		"node:worker":        "",
		"service:s-web":      "t-run",
		"node = n-one":       "t-run",
		"name:t-run":         "t-run",
	} {
		id := func(t swarm.Task) string { return t.ID }
		if got := matching(t, set, fieldTasks(), id, input); got != want {
			t.Errorf("%q matches %q for a caller who may not read the parents, want %q",
				input, got, want)
		}
	}
}

func TestFieldCatalog(t *testing.T) {
	catalog := cluster.FieldCatalog()

	var names []string

	for _, entry := range catalog {
		names = append(names, entry.Collection)

		if entry.Path != "/"+entry.Collection {
			t.Errorf("%s: path = %q", entry.Collection, entry.Path)
		}

		if entry.Text == "" {
			t.Errorf("%s does not say what a bare word matches", entry.Collection)
		}
	}

	want := "configs networks nodes ports secrets services stacks tasks volumes"
	if got := strings.Join(names, " "); got != want {
		t.Errorf("collections = %q, want %q", got, want)
	}

	if tasks := cluster.TaskFields(nil, nil).Info(); len(catalog[7].Fields) != len(tasks) {
		t.Errorf("tasks list %d fields, want %d", len(catalog[7].Fields), len(tasks))
	}
}
