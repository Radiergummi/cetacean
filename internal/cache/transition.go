package cache

import (
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/docker/docker/api/types/swarm"
)

// Transition is one value a change moved. From is empty on a create, and
// where the value before was never seen.
type Transition struct {
	Field string `json:"field"`
	From  string `json:"from,omitempty"`
	To    string `json:"to"`

	// At is when Docker says the value was reached, where it says: a task's
	// state. The entry's own time is when Cetacean saw the change, which a
	// poll or a full sync puts later.
	At time.Time `json:"at,omitzero"`
}

// The fields a transition can name, in the order an entry lists them.
const (
	TransitionState        = "state"
	TransitionAvailability = "availability"
	TransitionUpdateState  = "update_state"
	TransitionReplicas     = "replicas"
	TransitionImage        = "image"
)

// AppendTransition appends field's transition when there is a value to reach
// and it differs from the one before. A value that disappears records nothing.
func AppendTransition(transitions []Transition, field, from, to string) []Transition {
	if to == "" || from == to {
		return transitions
	}

	return append(transitions, Transition{Field: field, From: from, To: to})
}

// ReachedFailure reports whether e is a task entry whose state reached a
// failure. It can be a create: the task poll may first see a task once it died.
func (e HistoryEntry) ReachedFailure() bool {
	return e.Type == EventTask &&
		slices.ContainsFunc(e.Transitions, func(t Transition) bool {
			return t.Field == TransitionState && IsFailureState(swarm.TaskState(t.To))
		})
}

// taskTransitions is what now moved against old, and Docker's error when the
// move reached a failure state. A zero old means a create: From is empty.
func taskTransitions(old, now swarm.Task) (transitions []Transition, failure string) {
	transitions = AppendTransition(
		nil, TransitionState, string(old.Status.State), string(now.Status.State),
	)
	if len(transitions) == 0 {
		return nil, ""
	}

	transitions[0].At = now.Status.Timestamp
	if IsFailureState(now.Status.State) {
		failure = cutError(now.Status.Err)
	}

	return transitions, failure
}

func nodeTransitions(old, now swarm.Node) []Transition {
	transitions := AppendTransition(
		nil, TransitionState, string(old.Status.State), string(now.Status.State),
	)

	return AppendTransition(
		transitions, TransitionAvailability,
		string(old.Spec.Availability), string(now.Spec.Availability),
	)
}

func serviceTransitions(old, now swarm.Service) []Transition {
	transitions := AppendTransition(nil, TransitionUpdateState, updateState(old), updateState(now))
	transitions = AppendTransition(
		transitions, TransitionReplicas, replicaCount(old), replicaCount(now),
	)

	return AppendTransition(transitions, TransitionImage, serviceImage(old), serviceImage(now))
}

// MaxErrorLength is how many characters of Docker's error an entry keeps.
// The text is free-form, and a crash loop repeats it on every failure.
const MaxErrorLength = 1000

// cutError shortens text to MaxErrorLength characters, ending in an ellipsis.
func cutError(text string) string {
	if utf8.RuneCountInString(text) <= MaxErrorLength {
		return text
	}

	return string([]rune(text)[:MaxErrorLength-1]) + "…"
}

// updateState is empty for a service that was never updated.
func updateState(s swarm.Service) string {
	if s.UpdateStatus == nil {
		return ""
	}

	return string(s.UpdateStatus.State)
}

// replicaCount is empty for the modes that have none: global and the jobs.
func replicaCount(s swarm.Service) string {
	if s.Spec.Mode.Replicated == nil || s.Spec.Mode.Replicated.Replicas == nil {
		return ""
	}

	return strconv.FormatUint(*s.Spec.Mode.Replicated.Replicas, 10)
}

func serviceImage(s swarm.Service) string {
	if s.Spec.TaskTemplate.ContainerSpec == nil {
		return ""
	}

	return s.Spec.TaskTemplate.ContainerSpec.Image
}
