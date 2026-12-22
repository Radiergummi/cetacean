package api

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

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

// transitionTitle words an update from the most telling value it moved,
// without the error, and so a task first seen after it had failed. It is empty
// for an entry worded from its action: any other, and an update that moved nothing.
func transitionTitle(e cache.HistoryEntry) string {
	fromTransitions := e.Action == "update" || e.Action == "create" && e.ReachedFailure()
	if !fromTransitions {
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
		case cache.TransitionImage:
			return "Image changed"
		}
	}

	return ""
}

// transitionHeadline is transitionTitle followed by Docker's error, where a
// task failed. The dashboard's function of the same name answers the same.
func transitionHeadline(e cache.HistoryEntry) string {
	title := transitionTitle(e)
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
	first, size := utf8.DecodeRuneInString(readable)
	if size == 0 {
		return ""
	}

	return string(unicode.ToUpper(first)) + readable[size:]
}
