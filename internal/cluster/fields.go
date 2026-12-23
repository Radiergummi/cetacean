package cluster

import (
	"sync"

	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/swarm"
	"github.com/docker/docker/api/types/volume"

	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/filter"
	"github.com/radiergummi/cetacean/internal/query"
)

// CollectionFields is one entry of GET /api/filters.
type CollectionFields struct {
	Collection string            `json:"collection"` // "nodes", "services", …
	Path       string            `json:"path"`       // "/nodes"
	Text       string            `json:"text"`       // what a bare word matches
	Fields     []query.FieldInfo `json:"fields"`
}

// FieldCatalog lists what each collection can be queried by, sorted by
// collection. It needs no cache: a field's description never reads an item.
func FieldCatalog() []CollectionFields {
	entry := func(collection, text string, fields []query.FieldInfo) CollectionFields {
		return CollectionFields{
			Collection: collection, Path: "/" + collection, Text: text, Fields: fields,
		}
	}

	return []CollectionFields{
		entry("configs", "the config's name", ConfigFields().Info()),
		entry("networks", "the network's name", NetworkFields().Info()),
		entry("nodes", "the node's hostname", NodeFields().Info()),
		entry("ports", "the name of the service publishing the port", PortFields().Info()),
		entry("secrets", "the secret's name", SecretFields().Info()),
		entry("services", "the service's name", ServiceFields(nil).Info()),
		entry("stacks", "the stack's name", StackFields().Info()),
		entry("tasks", "the task's name, <service>.<slot>", TaskFields(nil, nil).Info()),
		entry("volumes", "the volume's name", VolumeFields().Info()),
	}
}

func textField[T any](name, description string, get func(T) string) query.Field[T] {
	return query.Field[T]{
		Name: name, Kind: query.Text, Description: description,
		Get: func(item T) query.Value { return query.TextValue(get(item)) },
	}
}

func keywordField[T any](
	name, description string,
	values []string,
	get func(T) string,
) query.Field[T] {
	field := textField(name, description, get)
	field.Kind, field.Values = query.Keyword, values

	return field
}

func numberField[T any](name, description string, get func(T) int64) query.Field[T] {
	return query.Field[T]{
		Name: name, Kind: query.Number, Description: description,
		Get: func(item T) query.Value { return query.NumberValue(get(item)) },
	}
}

// labelFields are the two every labeled resource has.
func labelFields[T any](labels func(T) map[string]string) []query.Field[T] {
	return []query.Field[T]{
		textField("stack", "the stack it belongs to", func(item T) string {
			return labels(item)[StackNamespaceLabel]
		}),
		labelField(labels),
	}
}

func labelField[T any](labels func(T) map[string]string) query.Field[T] {
	return query.Field[T]{
		Name: "label", Kind: query.Map,
		Description: "its labels; label:<key> for one being set, label.<key> for its value",
		Get:         func(item T) query.Value { return query.MapValue(labels(item)) },
	}
}

func timeFields[T any](meta func(T) swarm.Meta) []query.Field[T] {
	return []query.Field[T]{
		{
			Name: "created", Kind: query.Time, Description: "when it was created",
			Get: func(item T) query.Value { return query.TimeValue(meta(item).CreatedAt) },
		},
		{
			Name: "updated", Kind: query.Time, Description: "when it was last updated",
			Get: func(item T) query.Value { return query.TimeValue(meta(item).UpdatedAt) },
		},
	}
}

// namedSet is a set whose bare words are matched against a name, as search is.
func namedSet[T any](name func(T) string, fields ...query.Field[T]) query.Set[T] {
	return query.NewSet(func(item T, word string) bool {
		return ContainsFold(name(item), word)
	}, fields...)
}

// NodeFields is what a node list can be queried by.
func NodeFields() query.Set[swarm.Node] {
	hostname := func(n swarm.Node) string { return n.Description.Hostname }

	return namedSet(hostname,
		textField("id", "the node's ID", func(n swarm.Node) string { return n.ID }),
		textField("name", "the node's hostname", hostname),
		keywordField("state", "whether the node is up",
			[]string{"ready", "down", "unknown", "disconnected"},
			func(n swarm.Node) string { return string(n.Status.State) }),
		keywordField("role", "the node's role in the swarm",
			[]string{"manager", "worker"},
			func(n swarm.Node) string { return string(n.Spec.Role) }),
		keywordField("availability", "whether the node takes tasks",
			[]string{"active", "pause", "drain"},
			func(n swarm.Node) string { return string(n.Spec.Availability) }),
		labelField(func(n swarm.Node) map[string]string { return n.Spec.Labels }),
	)
}

// ServiceFields is what a service list can be queried by. The counts behind
// state are read once, by the first service whose state is asked for.
func ServiceFields(c *cache.Cache) query.Set[swarm.Service] {
	name := func(s swarm.Service) string { return s.Spec.Name }

	state := sync.OnceValue(func() func(swarm.Service) string {
		running := c.RunningTaskCounts()
		completed := c.CompletedJobTaskCounts()
		eligible := c.EligibleNodeCounts(c.ListServices()...)
		flapping := c.FlappingServices()

		return func(s swarm.Service) string {
			return DeriveServiceState(s,
				running[s.ID], completed[s.ID], EligibleIn(eligible, s.ID), flapping[s.ID])
		}
	})

	fields := []query.Field[swarm.Service]{
		textField("id", "the service's ID", func(s swarm.Service) string { return s.ID }),
		textField("name", "the service's name", name),
		textField("image", "the image reference", func(s swarm.Service) string {
			if s.Spec.TaskTemplate.ContainerSpec == nil {
				return ""
			}

			return s.Spec.TaskTemplate.ContainerSpec.Image
		}),
		keywordField("mode", "how the service is scheduled",
			[]string{"replicated", "global", "replicated-job", "global-job"},
			filter.ServiceMode),
		keywordField("state", "the state the dashboard shows",
			[]string{"running", "flapping", "pending", "failed", "updating", StateCompleted},
			func(s swarm.Service) string { return state()(s) }),
	}

	return namedSet(name, append(fields,
		labelFields(func(s swarm.Service) map[string]string { return s.Spec.Labels })...)...)
}

// taskStateValues is every state Docker gives a task, in the order it reaches them.
var taskStateValues = []string{
	"new", "pending", "allocated", "assigned", "accepted", "preparing", "ready", "starting",
	"running", "complete", "shutdown", "failed", "rejected", "remove", "orphaned",
}

// TaskFields is what a task list can be queried by. A service or node canRead
// refuses is matched by ID alone, so no query can confirm its name.
func TaskFields(c *cache.Cache, canRead func(resource string) bool) query.Set[swarm.Task] {
	name := func(t swarm.Task) string {
		if svc, ok := c.GetService(t.ServiceID); ok && admits(canRead, "service:"+svc.Spec.Name) {
			return TaskName(t, &svc)
		}

		return TaskName(t, nil)
	}

	container := func(t swarm.Task) swarm.ContainerSpec {
		if t.Spec.ContainerSpec == nil {
			return swarm.ContainerSpec{}
		}

		return *t.Spec.ContainerSpec
	}

	fields := []query.Field[swarm.Task]{
		textField("id", "the task's ID", func(t swarm.Task) string { return t.ID }),
		textField("name", "the task's name, <service>.<slot>", name),
		keywordField("state", "the state the task is in", taskStateValues,
			func(t swarm.Task) string { return string(t.Status.State) }),
		keywordField("desired_state", "the state the task should reach", taskStateValues,
			func(t swarm.Task) string { return string(t.DesiredState) }),
		textField("image", "the image reference",
			func(t swarm.Task) string { return container(t).Image }),
		numberField("exit_code", "the exit code, 0 until the task ends",
			func(t swarm.Task) int64 {
				if t.Status.ContainerStatus == nil || !cache.IsTerminalState(t.Status.State) {
					return 0
				}

				return int64(t.Status.ContainerStatus.ExitCode)
			}),
		textField("error", "the error Docker reports",
			func(t swarm.Task) string { return t.Status.Err }),
		{
			Name: "service", Kind: query.Ref, Description: "the service's name or full ID",
			Get: func(t swarm.Task) query.Value {
				return query.RefValue(EnrichTask(c, t, canRead).ServiceName, t.ServiceID)
			},
		},
		{
			Name: "node", Kind: query.Ref, Description: "the node's hostname or full ID",
			Get: func(t swarm.Task) query.Value {
				return query.RefValue(EnrichTask(c, t, canRead).NodeHostname, t.NodeID)
			},
		},
		numberField("slot", "the replica's number, 0 in a global service",
			func(t swarm.Task) int64 { return int64(t.Slot) }),
		{
			Name: "active", Kind: query.Bool,
			Description: "false once a task desired to be shut down has ended",
			Get: func(t swarm.Task) query.Value {
				return query.BoolValue(t.DesiredState != swarm.TaskStateShutdown ||
					!cache.IsTerminalState(t.Status.State))
			},
		},
	}

	return namedSet(name, append(fields,
		labelFields(func(t swarm.Task) map[string]string { return container(t).Labels })...)...)
}

// StackFields is what a stack list can be queried by.
func StackFields() query.Set[cache.Stack] {
	name := func(s cache.Stack) string { return s.Name }

	count := func(name string, ids func(cache.Stack) []string) query.Field[cache.Stack] {
		return numberField(name, "how many "+name+" the stack has",
			func(s cache.Stack) int64 { return int64(len(ids(s))) })
	}

	return namedSet(name,
		textField("name", "the stack's name", name),
		count("services", func(s cache.Stack) []string { return s.Services }),
		count("configs", func(s cache.Stack) []string { return s.Configs }),
		count("secrets", func(s cache.Stack) []string { return s.Secrets }),
		count("networks", func(s cache.Stack) []string { return s.Networks }),
		count("volumes", func(s cache.Stack) []string { return s.Volumes }),
	)
}

// ConfigFields is what a config list can be queried by.
func ConfigFields() query.Set[swarm.Config] {
	return versionedFields("config",
		func(c swarm.Config) string { return c.ID },
		func(c swarm.Config) swarm.Meta { return c.Meta },
		func(c swarm.Config) swarm.Annotations { return c.Spec.Annotations })
}

// SecretFields is what a secret list can be queried by, which never includes
// the secret's data.
func SecretFields() query.Set[swarm.Secret] {
	return versionedFields("secret",
		func(s swarm.Secret) string { return s.ID },
		func(s swarm.Secret) swarm.Meta { return s.Meta },
		func(s swarm.Secret) swarm.Annotations { return s.Spec.Annotations })
}

func versionedFields[T any](
	kind string,
	id func(T) string,
	meta func(T) swarm.Meta,
	annotations func(T) swarm.Annotations,
) query.Set[T] {
	name := func(item T) string { return annotations(item).Name }

	fields := []query.Field[T]{
		textField("id", "the "+kind+"'s ID", id),
		textField("name", "the "+kind+"'s name", name),
	}
	fields = append(fields, timeFields(meta)...)
	fields = append(fields,
		labelFields(func(item T) map[string]string { return annotations(item).Labels })...)

	return namedSet(name, fields...)
}

// NetworkFields is what a network list can be queried by.
func NetworkFields() query.Set[network.Summary] {
	name := func(n network.Summary) string { return n.Name }

	fields := []query.Field[network.Summary]{
		textField("id", "the network's ID", func(n network.Summary) string { return n.ID }),
		textField("name", "the network's name", name),
		textField(
			"driver",
			"the network driver",
			func(n network.Summary) string { return n.Driver },
		),
		keywordField("scope", "how far the network reaches",
			[]string{"swarm", "local", "global"},
			func(n network.Summary) string { return n.Scope }),
	}

	return namedSet(name, append(fields,
		labelFields(func(n network.Summary) map[string]string { return n.Labels })...)...)
}

// VolumeFields is what a volume list can be queried by.
func VolumeFields() query.Set[volume.Volume] {
	name := func(v volume.Volume) string { return v.Name }

	fields := []query.Field[volume.Volume]{
		textField("name", "the volume's name", name),
		textField("driver", "the volume driver", func(v volume.Volume) string { return v.Driver }),
		textField("scope", "how far the volume reaches",
			func(v volume.Volume) string { return v.Scope }),
	}

	return namedSet(name, append(fields,
		labelFields(func(v volume.Volume) map[string]string { return v.Labels })...)...)
}

// PortFields is what a list of published ports can be queried by. A listed
// port's service is readable, so its name is safe to match.
func PortFields() query.Set[cache.PublishedPort] {
	return namedSet(func(p cache.PublishedPort) string { return p.ServiceName },
		numberField("published", "the port clients connect to",
			func(p cache.PublishedPort) int64 { return int64(p.PublishedPort) }),
		numberField("target", "the port inside the container",
			func(p cache.PublishedPort) int64 { return int64(p.TargetPort) }),
		keywordField("protocol", "the transport protocol",
			[]string{"tcp", "udp", "sctp"},
			func(p cache.PublishedPort) string { return string(p.Protocol) }),
		keywordField("mode", "how the port is published",
			[]string{"ingress", "host"},
			func(p cache.PublishedPort) string { return string(p.PublishMode) }),
		query.Field[cache.PublishedPort]{
			Name: "service", Kind: query.Ref, Description: "the service's name or full ID",
			Get: func(p cache.PublishedPort) query.Value {
				return query.RefValue(p.ServiceName, p.ServiceID)
			},
		},
		textField("stack", "the stack the service belongs to",
			func(p cache.PublishedPort) string { return p.Stack }),
		numberField("nodes", "how many nodes hold a host-mode port",
			func(p cache.PublishedPort) int64 { return int64(len(p.Nodes)) }),
	)
}
