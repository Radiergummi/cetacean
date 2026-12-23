package mcp

import (
	mcplib "github.com/mark3labs/mcp-go/mcp"

	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/cluster"
	"github.com/radiergummi/cetacean/internal/mcp/projection"
)

// readTools returns the tier 0 tools: parameterized reads, ungated by operations
// level. Each ACL-filters its own results, so a caller with no grants still
// sees them and gets empty answers rather than errors. See toolCatalog for the
// conventions every entry follows.
func (s *Server) readTools() []toolDef {
	return []toolDef{
		{
			tool: mcplib.NewTool(
				"get_logs",
				mcplib.WithToolTitle("Read service or task logs"),
				mcplib.WithDescription(
					"Fetch recent log lines from one service, one task, a whole stack, or the whole cluster. Name exactly one scope: `service` merges the output of every live replica; `task` reads a single replica and is the only way to reach one that has already exited; `stack` and `cluster` merge across services server-side, so grepping the cluster is one call rather than one per service, and every line says which service it came from. Swarm discards a task's output once its record falls out of the history window (five per replica slot by default), so on a service restarting in a loop that history is only seconds deep and should be read first. Narrow with `contains` for a substring, `level` for a minimum severity and `since` for a start time — on a wide read `contains` is what keeps the answer small. A wide read covers at most 25 services and reports any it could not reach in `errors` rather than failing. To wait for something to be logged — a job finishing, a deploy's first error — pass `wait`: when nothing after `since` matches, the call blocks until a matching line arrives and returns it at once. To follow a log, call again with `wait`, passing the returned `cursor` as `since`; `timedOut` says the wait ran out with nothing matching.",
				),
				mcplib.WithOutputSchema[LogResourceResponse](),
				mcplib.WithReadOnlyHintAnnotation(true),
				mcplib.WithDestructiveHintAnnotation(false),
				mcplib.WithIdempotentHintAnnotation(true),
				mcplib.WithOpenWorldHintAnnotation(false),
				mcplib.WithString("service",
					mcplib.Description(
						"Service ID or name to read logs from, merged across its live replicas. Mutually exclusive with `task`.",
					),
				),
				mcplib.WithString("task",
					mcplib.Description(
						"Task ID to read logs from, including a task that has already exited. Mutually exclusive with `service`.",
					),
				),
				mcplib.WithString("stack",
					mcplib.Description(
						"Stack name; merges the logs of every service in it. Mutually exclusive with `service` and `task`.",
					),
				),
				mcplib.WithBoolean("cluster",
					mcplib.Description(
						"Read every service in the cluster, merged. Mutually exclusive with `service`, `task` and `stack`.",
					),
				),
				mcplib.WithString("contains",
					mcplib.Description(
						"Keep only lines containing this substring (case-insensitive). Applied server-side, so a wide read costs the matches rather than every line.",
					),
				),
				mcplib.WithNumber(
					"tail",
					mcplib.Description(
						"Number of recent log lines to return in all: the newest of the lines merged across replicas, or across services on a stack or cluster read. Default 100, at most 1000.",
					),
				),
				mcplib.WithString(
					"since",
					mcplib.Description(
						"RFC 3339 timestamp; only return lines emitted strictly after this time.",
					),
				),
				mcplib.WithNumber(
					"wait",
					mcplib.Description(
						"Seconds to block when no line after `since` matches, at most 300; returns as soon as one does. With `wait`, `since` defaults to now. Not accepted with `cluster`.",
					),
				),
				mcplib.WithString(
					"level",
					mcplib.Enum(logLevelNames()...),
					mcplib.Description(
						"Minimum log level. Best-effort — depends on the service emitting structured levels.",
					),
				),
			),
			gate:    toolGate{"service", "read"},
			handler: s.toolGetLogs,
			widget:  "logs",
		},
		{
			tool: mcplib.NewTool(
				"find",
				mcplib.WithToolTitle("Find cluster resources"),
				mcplib.WithDescription(
					"Locate cluster resources. Give `type` (nodes, services, tasks, stacks, configs, secrets, networks, or volumes) to enumerate that type, paged, optionally narrowed by query/state/stack/node/image/label; the returned records are the same ones the cetacean:// resources expose, filtered to what the caller may see. Omit `type` and give `query` to search by name, label, or image reference across every type at once, returned as one list sorted by name, each row carrying its own type; there `limit` caps the matches per type and there is no paging, so `total` counts every match across the cluster and `counts` breaks it down per type — narrow with `type` to page through one of them. Use the cross-type search to locate a resource before fetching its details or applying a write; use a typed listing to browse or tabulate a whole type. Configs and secrets list the newest version of each group rotation left behind and any older one still in use, unless `versions` is `all` or a `query` or `label` is given.",
				),
				mcplib.WithOutputSchema[findResult](),
				mcplib.WithReadOnlyHintAnnotation(true),
				mcplib.WithDestructiveHintAnnotation(false),
				mcplib.WithIdempotentHintAnnotation(true),
				mcplib.WithOpenWorldHintAnnotation(false),
				mcplib.WithString(
					"type",
					mcplib.Enum(listableResourceTypes...),
					mcplib.Description(
						"Resource type to enumerate. Omit to search across every type at once (requires `query`).",
					),
				),
				mcplib.WithString(
					"query",
					mcplib.Description(
						"Substring to match against resource names — and, when `type` is omitted, also labels and image references. Case-insensitive. Required when `type` is omitted.",
					),
				),
				mcplib.WithString("state",
					mcplib.Description(
						"With `type`, keep only rows whose derived state matches exactly (case-insensitive).",
					),
				),
				mcplib.WithString("stack",
					mcplib.Description(
						"With `type`, keep only rows in this stack namespace (exact match, case-insensitive).",
					),
				),
				mcplib.WithString("node",
					mcplib.Description(
						"With `type: tasks`, keep only rows running on a node whose hostname contains this (case-insensitive).",
					),
				),
				mcplib.WithString("image",
					mcplib.Description(
						"With `type: services`, keep only rows whose image contains this (case-insensitive).",
					),
				),
				mcplib.WithString("label",
					mcplib.Description(
						"With `type`, keep only rows carrying this label: `key` for presence, `key=value` for an exact value.",
					),
				),
				mcplib.WithString("versions",
					mcplib.Enum("newest", "all"),
					mcplib.Description(
						"With `type: configs` or `secrets`: `newest` lists the newest readable version of each group of versions and every older one a service's current spec uses (`inUse`), with `olderVersions` counting the rest; `all` lists every version. The default is `newest`, or `all` when `query` or `label` is given, so an older version can be found by name; `stack`, `state`, `node` and `image` keep `newest`.",
					),
				),
				mcplib.WithNumber("limit",
					mcplib.Description(
						"With `type`, the maximum records to return (default and maximum 200). Without `type`, the maximum matches per resource type in the cross-type search (default 3).",
					),
				),
				mcplib.WithNumber("offset",
					mcplib.Description(
						"With `type`, records to skip, for paging. Default 0. Ignored in the cross-type search.",
					),
				),
				mcplib.WithBoolean("raw",
					mcplib.Description(
						"With `type`, add each match's untouched resource record to the result, under `raw`, beside the compact rows. Default false.",
					),
				),
			),
			handler: s.toolFind,
			widget:  "table",
		},
		{
			tool: mcplib.NewTool(
				"describe",
				mcplib.WithToolTitle("Describe one cluster resource"),
				mcplib.WithDescription(
					"Return everything needed to act on one resource: its derived state, the reason Swarm gave for that state when it is not healthy, how long the state has held, the type-specific facts (a service's image, replica counts, reserved CPU in cores and memory in bytes, ports, placement constraints and environment variable *names*; a node's role, availability, capacity; a network's driver, subnets and address use), the resources it references or is referenced by, and the recent task failures behind a failing state. A service, node, config or secret also carries its `version`; pass a service's or node's as the `version` argument of a following edit to have that edit refused, rather than applied, if the resource changes in between. Name the type in the singular (service, node, task, stack, config, secret, network, volume) and give an ID or a name. Use this instead of a resource read when following up on a finding from find or get_recommendations; secret payloads and environment variable values are never returned.",
				),
				mcplib.WithOutputSchema[describeResult](),
				mcplib.WithReadOnlyHintAnnotation(true),
				mcplib.WithDestructiveHintAnnotation(false),
				mcplib.WithIdempotentHintAnnotation(true),
				mcplib.WithOpenWorldHintAnnotation(false),
				mcplib.WithString("type",
					mcplib.Required(),
					mcplib.Enum(describableTypeNames()...),
					mcplib.Description(
						"Resource type, singular — where `find`'s is plural.",
					),
				),
				mcplib.WithString("id",
					mcplib.Required(),
					mcplib.Description(
						"The resource's ID, or its name (hostname for a node, name for a stack or volume).",
					),
				),
				mcplib.WithBoolean("raw",
					mcplib.Description(
						"Add the untouched Docker record to the result, under `raw`, beside the digest. Default false.",
					),
				),
			),
			handler: s.toolDescribe,
		},
		{
			tool: mcplib.NewTool(
				"get_topology",
				mcplib.WithToolTitle("Get cluster topology"),
				mcplib.WithDescription(
					"Return the cluster as a graph. The network view joins services to the overlay networks they attach to, answering which services can reach each other; the placement view joins cluster nodes to the services they run, answering what runs where; the drain-impact view takes a `node` and joins the services running on it to the nodes that could take them, answering what would move if you drained it and what could not. In drain-impact a service with no edges is stranded and its `detail` names the placement constraint that blocked it — check this before draining a node rather than discovering it afterwards. Use this instead of listing services and nodes separately when the question is about relationships.",
				),
				mcplib.WithOutputSchema[cluster.TopologyGraph](),
				mcplib.WithReadOnlyHintAnnotation(true),
				mcplib.WithDestructiveHintAnnotation(false),
				mcplib.WithIdempotentHintAnnotation(true),
				mcplib.WithOpenWorldHintAnnotation(false),
				mcplib.WithString(
					"view",
					mcplib.Enum(
						cluster.TopologyViewNetwork,
						cluster.TopologyViewPlacement,
						cluster.TopologyViewDrainImpact,
					),
					mcplib.Description(
						"Which projection to return: \"network\" (services joined to overlay networks, the default), \"placement\" (cluster nodes joined to the services they run), or \"drain-impact\" (the services on one node joined to the nodes that could take them; requires `node`).",
					),
				),
				mcplib.WithString(
					"node",
					mcplib.Description(
						"Node ID or hostname to assess. Required by the \"drain-impact\" view and ignored by the others.",
					),
				),
			),
			elicits: true,
			handler: s.toolGetTopology,
			widget:  "topology",
		},
		{
			tool: mcplib.NewTool(
				"get_metrics",
				mcplib.WithToolTitle("Chart a resource metric"),
				mcplib.WithDescription(
					"Return a time series of CPU, memory or network use, over the last hour, six hours, day or week. Chart one resource by naming `target` \"service\" or \"node\" with its `id`. Rank instead by asking for `top`: `target` \"cluster\" ranks the busiest services cluster-wide (or nodes, with `by`), and `target` \"node\" with an `id` and `top` ranks the services running on that one host — which is how to answer what is using the most CPU, and why a given node is hot. A ranking returns one series per member, named the way the cluster names it. Requires Prometheus (and cAdvisor for service metrics, node-exporter for node metrics); a Cetacean without them reports that metrics are unavailable rather than returning empty series. Cetacean owns the queries — name a target and a metric, not PromQL.",
				),
				mcplib.WithOutputSchema[metricsResult](),
				mcplib.WithReadOnlyHintAnnotation(true),
				mcplib.WithDestructiveHintAnnotation(false),
				mcplib.WithIdempotentHintAnnotation(true),
				mcplib.WithOpenWorldHintAnnotation(false),
				mcplib.WithString("target",
					mcplib.Required(),
					mcplib.Enum(metricTargetService, metricTargetNode, metricTargetCluster),
					mcplib.Description(
						"What to measure: \"service\", \"node\", or \"cluster\" to rank across the whole cluster.",
					),
				),
				mcplib.WithString("id",
					mcplib.Description(
						"The service (ID or name) or node (ID or hostname) to measure. Required for the \"service\" and \"node\" targets; the \"cluster\" target takes none.",
					),
				),
				mcplib.WithNumber("top",
					mcplib.Description(
						"Return a ranking of the busiest members rather than one resource's own series: the top N (default 5, maximum 10). With target \"cluster\" it ranks the whole cluster; with target \"node\" it ranks the services running on that node.",
					),
				),
				mcplib.WithString("by",
					mcplib.Enum(rankByService, rankByNode),
					mcplib.Description(
						"What a cluster-wide ranking ranks: \"service\" (default) or \"node\". Ignored by every other target.",
					),
				),
				mcplib.WithString("metric",
					mcplib.Enum(metricNames(metricCatalog[metricTargetService])...),
					mcplib.Description(
						"Which metric: \"cpu\" (default), \"memory\" or \"network\". Service CPU is percent of a core and service memory is bytes; node CPU and memory are percentages. Network is two series, receive and transmit, in bytes per second — a ranking sums the two, since it asks which member moves the most traffic.",
					),
				),
				mcplib.WithString("range",
					mcplib.Enum(rangeNames()...),
					mcplib.Description(
						"Window to chart: \"1h\" (default), \"6h\", \"24h\" or \"7d\".",
					),
				),
			),
			elicits: true,
			handler: s.toolGetMetrics,
			widget:  "metrics",
		},
		{
			tool: mcplib.NewTool(
				"get_recommendations",
				mcplib.WithToolTitle("Get cluster recommendations"),
				mcplib.WithDescription(
					"Return what Cetacean's recommendation engine currently finds: over- and under-provisioned resources, missing health checks or restart policies, flaky services, single-replica risks, manager workload imbalance, overlay networks running out of addresses, uneven node distribution and old config or secret versions nothing uses. Each entry carries a severity, the resource it concerns and why it was raised. Only findings about resources the caller may read are returned.",
				),
				mcplib.WithOutputSchema[recommendationsResult](),
				mcplib.WithReadOnlyHintAnnotation(true),
				mcplib.WithDestructiveHintAnnotation(false),
				mcplib.WithIdempotentHintAnnotation(true),
				mcplib.WithOpenWorldHintAnnotation(false),
				mcplib.WithString("severity",
					mcplib.Description(
						"Return only findings of this severity: \"critical\", \"warning\" or \"info\". Omit for all of them.",
					),
				),
			),
			handler: s.toolGetRecommendations,
			widget:  "recommendations",
		},
		{
			tool: mcplib.NewTool(
				"get_published_ports",
				mcplib.WithToolTitle("List published ports"),
				mcplib.WithDescription(
					"Return every port the cluster's services publish, by port: the published and target port, protocol, publish mode, and the service and stack publishing it. An ingress port is bound on every node; a host-mode port names the node IDs binding it. Use it to answer which service owns a port, or whether one is free. Only ports of services the caller may read are returned.",
				),
				mcplib.WithOutputSchema[portsResult](),
				mcplib.WithReadOnlyHintAnnotation(true),
				mcplib.WithDestructiveHintAnnotation(false),
				mcplib.WithIdempotentHintAnnotation(true),
				mcplib.WithOpenWorldHintAnnotation(false),
				mcplib.WithNumber("port",
					mcplib.Description("Return only this published port. Omit for all of them."),
				),
			),
			handler: s.toolGetPublishedPorts,
		},
		{
			tool: mcplib.NewTool(
				"get_events",
				mcplib.WithToolTitle("Read the cluster change timeline"),
				mcplib.WithDescription(
					"Return what changed in the cluster and when — resource creates, updates and deletes — newest first, narrowed by time, type or a single resource. Use it to answer what happened overnight, whether a fault is new, and what else changed around the moment something broke; pair it with get_logs, whose lines carry timestamps in the same format, to read changes and output on one timeline — merge the two on time, not by field name, since an event is `at`/`kind`/`type`/`name`/`resourceId`/`message` and a log line is `timestamp`/`message`/`stream`/`attrs`. Filtering by `types` is usually necessary: a service restarting in a loop produces a task event every few seconds and buries everything else. A change's `transitions` say what it moved, each from one value to another: a task's or node's `state`, a node's `availability`, a service's `update_state`, `replicas` and `image`. A task failed when its `state` reached `failed`, `rejected` or `orphaned`, whatever the action: a task first seen after it died is a create. Its `error` is Docker's reason. An entry of kind `gap` is a window from `at` to `until` when Cetacean was not watching: changes made then are missing, so read it as unknown, not as quiet. A gap with `recoveredFrom` had changes read back from Docker's event log: entries marked `recovered` sit inside it, complete from `recoveredFrom` for every type but tasks, whose changes stay unknown. A gap names no resource and passes every filter but the time window and `kinds`. An entry of kind `annotation` is a note a person or agent wrote, with `text` and `tags`, about the moment at `at` or the range to `until` — a load test, a deploy, why something was rolled back; it is listed with its resources' changes and, when it names none, with every resource's. Its `id` and `version` are what update_annotation and delete_annotation take. `trackingSince` is the oldest change held; the timeline says nothing about earlier, though an annotation may be older.",
				),
				mcplib.WithOutputSchema[eventsResult](),
				mcplib.WithReadOnlyHintAnnotation(true),
				mcplib.WithDestructiveHintAnnotation(false),
				mcplib.WithIdempotentHintAnnotation(true),
				mcplib.WithOpenWorldHintAnnotation(false),
				mcplib.WithString("since",
					mcplib.Description(
						"RFC 3339 timestamp; only entries strictly after this time.",
					),
				),
				mcplib.WithString("until",
					mcplib.Description(
						"RFC 3339 timestamp; only entries at or before this time.",
					),
				),
				mcplib.WithArray("types",
					mcplib.Description(
						"Resource types to include: node, service, task, stack, config, secret, network, volume. Omit for all. Gaps are included whatever this says, and so are annotations naming no resource.",
					),
					mcplib.Items(map[string]any{"type": "string"}),
				),
				mcplib.WithString("resource",
					mcplib.Description(
						"Only entries for this resource, named by its ID or its name. "+
							"A service's include its tasks' unless `types` leaves out task, "+
							"and the annotations on its stack. A stack's include its services' changes. "+
							"A name is resolved against `types` when exactly one is given, "+
							"and otherwise only when no other type claims it.",
					),
				),
				mcplib.WithArray("kinds",
					mcplib.Description(
						"Kinds of entry to include: change, gap, annotation. Omit for all.",
					),
					mcplib.Items(map[string]any{
						"type": "string",
						"enum": []string{cache.KindChange, cache.KindGap, cache.KindAnnotation},
					}),
				),
				mcplib.WithArray("tags",
					mcplib.Description(
						"Only annotations carrying every one of these tags, or any of them with `matchAny`. Changes are left out; gaps stay.",
					),
					mcplib.Items(map[string]any{"type": "string"}),
				),
				mcplib.WithBoolean("matchAny",
					mcplib.Description(
						"With `tags`, keep an annotation carrying any of them rather than every one.",
					),
				),
				mcplib.WithArray("authors",
					mcplib.Description(
						"Only what an actor with one of these subjects did: the annotations they wrote and the changes they made through Cetacean. Gaps stay.",
					),
					mcplib.Items(map[string]any{"type": "string"}),
				),
				mcplib.WithString("search",
					mcplib.Description(
						"Only entries showing each of these words, ignoring case: a change's resource name (also as stack/name, a task's as service.slot), the start of its ID, its type, action and actor, the values it moved and its error; an annotation's text, tags, resource names and author. Gaps stay.",
					),
				),
				mcplib.WithNumber("limit",
					mcplib.Description(
						"Maximum entries to return (default 100, maximum 500).",
					),
				),
			),
			handler: s.toolGetEvents,
		},
		{
			tool: mcplib.NewTool(
				"get_cluster_status",
				mcplib.WithToolTitle("Check overall cluster health"),
				mcplib.WithDescription(
					"Answer whether the cluster is healthy and, when it is not, name what is wrong: the services not in their desired state or restarting in a loop, the nodes that are down or draining, the rollouts in flight, how much CPU and memory is reserved against what the cluster has, and the manager quorum: how many managers are reachable and how many more failures it survives. Start here — it is the one call that says whether to look further and where, and every entry carries the id and name to describe next.",
				),
				mcplib.WithOutputSchema[projection.ClusterStatus](),
				mcplib.WithReadOnlyHintAnnotation(true),
				mcplib.WithDestructiveHintAnnotation(false),
				mcplib.WithIdempotentHintAnnotation(true),
				mcplib.WithOpenWorldHintAnnotation(false),
			),
			handler: s.toolGetClusterStatus,
		},
		{
			tool: mcplib.NewTool(
				"watch",
				mcplib.WithToolTitle("Wait for a service to settle"),
				mcplib.WithDescription(
					"Block until a service has reached its desired state — every replica running and no rolling update in flight — then report whether it settled and how long it took. Use it after a deploy or a scale instead of describing the service in a loop. On a timeout it reports how far the rollout actually got (\"waiting: 1/3 replicas running\"), which is the answer when a deploy is stuck. The wait cannot be cancelled once started, so `timeout` is the real bound; it defaults to 60 seconds and is capped at 5 minutes.",
				),
				mcplib.WithOutputSchema[watchResult](),
				mcplib.WithReadOnlyHintAnnotation(true),
				mcplib.WithDestructiveHintAnnotation(false),
				mcplib.WithIdempotentHintAnnotation(true),
				mcplib.WithOpenWorldHintAnnotation(false),
				mcplib.WithString("service",
					mcplib.Required(),
					mcplib.Description("Service ID or name to wait on."),
				),
				mcplib.WithNumber("timeout",
					mcplib.Description(
						"Seconds to wait before giving up (default 60, maximum 300).",
					),
				),
			),
			gate:    toolGate{"service", "read"},
			handler: s.toolWatch,
		},
	}
}
