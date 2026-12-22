package api

import (
	"cmp"
	"strconv"
	"strings"
	"time"

	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/cluster"
	"github.com/radiergummi/cetacean/internal/recommendations"
)

// csvColumn is one column: the cluster.Row key it reads, and what to head it.
// The header is given because one key means different things per type — detail
// is a service's image, a node's role, a task's node, a network's driver.
type csvColumn struct {
	key    string
	header string
}

// value reads this column off a row. A count renders its zero, unlike the
// JSON: a service scaled to nothing has zero replicas, and that is a fact.
func (c csvColumn) value(row cluster.Row) string {
	switch c.key {
	case "name":
		return row.Name
	case "stack":
		return row.Stack
	case "state":
		return row.State
	case "detail":
		return row.Detail
	case "id":
		return row.ID
	case "desired":
		return strconv.Itoa(row.Desired)
	case "running":
		return strconv.Itoa(row.Running)
	case "versionOf":
		return row.VersionOf
	case "newestVersion":
		return strconv.FormatBool(row.NewestVersion)
	case "usedBy":
		if row.UsedBy == nil {
			return ""
		}
		return strconv.Itoa(*row.UsedBy)
	default:
		return ""
	}
}

// csvRowColumns is what each type shows, keyed by the singular name a Row
// carries. TestCSVColumnsMatchTheWidget holds it to the widget's copy.
var csvRowColumns = map[string][]csvColumn{
	"service": {
		{"name", "name"},
		{"stack", "stack"},
		{"state", "state"},
		{"detail", "image"},
		{"desired", "desired"},
		{"running", "running"},
		{"id", "id"},
	},
	"node":    {{"name", "name"}, {"state", "state"}, {"detail", "role"}, {"id", "id"}},
	"task":    {{"name", "name"}, {"state", "state"}, {"detail", "node"}, {"id", "id"}},
	"stack":   {{"name", "name"}, {"desired", "services"}, {"id", "id"}},
	"config":  versionedColumns,
	"secret":  versionedColumns,
	"network": {{"name", "name"}, {"stack", "stack"}, {"detail", "driver"}, {"id", "id"}},
	"volume":  {{"name", "name"}, {"stack", "stack"}, {"detail", "driver"}, {"id", "id"}},
}

// versionedColumns are a config's or secret's: every version is exported, so
// each row says which group it is in, whether it is the newest, and who uses it.
var versionedColumns = []csvColumn{
	{"name", "name"},
	{"stack", "stack"},
	{"versionOf", "version of"},
	{"newestVersion", "newest"},
	{"usedBy", "used by"},
	{"id", "id"},
}

// csvFallbackColumns answers for a type the map has not been taught about: a
// Row carries these four whatever it describes.
var csvFallbackColumns = []csvColumn{
	{"name", "name"},
	{"state", "state"},
	{"detail", "detail"},
	{"id", "id"},
}

func csvColumnsFor(resourceType string) []csvColumn {
	if columns, ok := csvRowColumns[resourceType]; ok {
		return columns
	}

	return csvFallbackColumns
}

// csvTableForHistory renders the change feed, which is not a Row: an entry is
// an event, and what a reader wants from it is when.
func csvTableForHistory(entries []cache.HistoryEntry) csvTable {
	table := csvTable{
		header: []string{
			"timestamp", "type", "action", "name", "id",
			"actor", "provider", "client", "transport", "kind", "until",
			"text", "tags", "resources", "recovered", "recoveredFrom",
			"transitions", "error",
		},
		records: make([][]string, 0, len(entries)),
	}

	for _, entry := range entries {
		var actor cache.Actor
		if entry.Actor != nil {
			actor = *entry.Actor
		}

		var until, recoveredFrom, recovered string
		if !entry.Until.IsZero() {
			until = entry.Until.UTC().Format(time.RFC3339)
		}

		if !entry.RecoveredFrom.IsZero() {
			recoveredFrom = entry.RecoveredFrom.UTC().Format(time.RFC3339)
		}

		if entry.Recovered {
			recovered = "true"
		}

		// An annotation's row names the note and what it is about; a change's
		// resource is in its own columns.
		id, resources := entry.ResourceID, ""
		if entry.Kind == cache.KindAnnotation {
			id = strconv.FormatUint(entry.ID, 10)
			resources = csvAnnotationResources(entry.Resources)
		}

		table.records = append(table.records, []string{
			entry.Timestamp.UTC().Format(time.RFC3339),
			string(entry.Type),
			entry.Action,
			entry.Name,
			id,
			actor.DisplayName(),
			actor.Provider,
			actor.Client,
			string(actor.Transport),
			entry.Kind,
			until,
			entry.Text,
			strings.Join(entry.Tags, ","),
			resources,
			recovered,
			recoveredFrom,
			csvTransitions(entry.Transitions),
			entry.Error,
		})
	}

	return table
}

// csvAnnotationResources joins an annotation's resources as type:name pairs,
// or says "cluster" for a cluster-wide one.
func csvAnnotationResources(resources []cache.AnnotationResource) string {
	if len(resources) == 0 {
		return "cluster"
	}

	pairs := make([]string, len(resources))
	for i, r := range resources {
		pairs[i] = string(r.Type) + ":" + cmp.Or(r.Name, r.ID)
	}

	return strings.Join(pairs, ",")
}

func csvTableForRecommendations(results []recommendations.Recommendation) csvTable {
	table := csvTable{
		header: []string{
			"severity", "category", "scope", "target", "resource",
			"message", "current", "configured", "suggested",
		},
		records: make([][]string, 0, len(results)),
	}

	for _, result := range results {
		table.records = append(table.records, []string{
			string(result.Severity),
			string(result.Category),
			string(result.Scope),
			result.TargetName,
			result.Resource,
			result.Message,
			csvNumber(result.Current),
			csvNumber(result.Configured),
			csvNumber(result.Suggested),
		})
	}

	return table
}

// csvNumber leaves an absent measurement blank and writes a present one, zero
// included: a service using no CPU measured zero, and blanking that reads as
// though nothing was measured.
func csvNumber(value *float64) string {
	if value == nil {
		return ""
	}

	return strconv.FormatFloat(*value, 'f', -1, 64)
}

func csvTableForRows(resourceType string, rows []cluster.Row) csvTable {
	columns := csvColumnsFor(resourceType)

	table := csvTable{
		header:  make([]string, len(columns)),
		records: make([][]string, 0, len(rows)),
	}

	for i, column := range columns {
		table.header[i] = column.header
	}

	for _, row := range rows {
		record := make([]string, len(columns))
		for i, column := range columns {
			record[i] = column.value(row)
		}

		table.records = append(table.records, record)
	}

	return table
}

// csvTransitions renders what a change moved as "field: from -> to", or
// "field: to" where nothing came before, joined with "; ".
func csvTransitions(transitions []cache.Transition) string {
	cells := make([]string, 0, len(transitions))

	for _, t := range transitions {
		if t.From == "" {
			cells = append(cells, t.Field+": "+t.To)
			continue
		}

		cells = append(cells, t.Field+": "+t.From+" -> "+t.To)
	}

	return strings.Join(cells, "; ")
}
