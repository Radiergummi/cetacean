package api

import (
	"slices"
	"strings"

	"github.com/docker/docker/api/types/swarm"

	"github.com/radiergummi/cetacean/internal/cache"
)

// The wording of an update that carries transitions. The dashboard words the
// same entries in frontend/src/lib/timeline.ts, and both are held to
// testdata/change-wording.json.

// wordingOrder is which transition words an entry that carries several.
var wordingOrder = []string{
	cache.TransitionState,
	cache.TransitionUpdateState,
	cache.TransitionAvailability,
	cache.TransitionReplicas,
	cache.TransitionImage,
}

var taskStateWording = map[string]string{
	"failed":   "Failed",
	"rejected": "Rejected",
	"orphaned": "Orphaned",
	"running":  "Started",
	"complete": "Completed",
	"shutdown": "Shut down",
}

var nodeStateWording = map[string]string{
	"down":         "Went down",
	"ready":        "Came up",
	"disconnected": "Disconnected",
	"unknown":      "State unknown",
}

var updateStateWording = map[string]string{
	"updating":           "Update started",
	"paused":             "Update paused",
	"completed":          "Update completed",
	"rollback_started":   "Rollback started",
	"rollback_paused":    "Rollback paused",
	"rollback_completed": "Rolled back",
}

var availabilityWording = map[string]string{
	"drain":  "Drained",
	"pause":  "Paused",
	"active": "Activated",
}

// changeTitle words an update from the most telling value it moved, without
// the error, and so a task first seen after it had failed. It is empty for an
// entry worded from its action: any other, and an update that moved nothing.
func changeTitle(e cache.HistoryEntry) string {
	if e.Action != "update" && (e.Action != "create" || !taskFailed(e)) {
		return ""
	}

	for _, field := range wordingOrder {
		i := slices.IndexFunc(
			e.Transitions,
			func(t cache.Transition) bool { return t.Field == field },
		)
		if i < 0 {
			continue
		}

		moved := e.Transitions[i]

		switch field {
		case cache.TransitionState:
			if e.Type == cache.EventNode {
				return worded(nodeStateWording, moved.To)
			}

			return worded(taskStateWording, moved.To)
		case cache.TransitionUpdateState:
			return worded(updateStateWording, moved.To)
		case cache.TransitionAvailability:
			return worded(availabilityWording, moved.To)
		case cache.TransitionReplicas:
			if moved.From == "" {
				return "Scaled to " + moved.To
			}

			return "Scaled from " + moved.From + " to " + moved.To
		default:
			return "Image changed"
		}
	}

	return ""
}

// taskFailed reports whether e is a task entry whose state reached a failure.
// The task poll can see a replacement only after it died, as a create.
func taskFailed(e cache.HistoryEntry) bool {
	return e.Type == cache.EventTask &&
		slices.ContainsFunc(e.Transitions, func(t cache.Transition) bool {
			return t.Field == cache.TransitionState && cache.IsFailureState(swarm.TaskState(t.To))
		})
}

// changeHeadline is changeTitle followed by Docker's error, where a task failed.
func changeHeadline(e cache.HistoryEntry) string {
	title := changeTitle(e)
	if title == "" || e.Error == "" {
		return title
	}

	return title + ": " + strings.TrimPrefix(e.Error, "task: ")
}

// worded is value's wording, or the value itself made readable when this
// version has none: a later Docker may name a state this table lacks.
func worded(wording map[string]string, value string) string {
	if known, ok := wording[value]; ok {
		return known
	}

	readable := strings.ReplaceAll(value, "_", " ")
	if readable == "" {
		return ""
	}

	return strings.ToUpper(readable[:1]) + readable[1:]
}
