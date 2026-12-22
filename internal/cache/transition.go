package cache

import (
	"strconv"

	"github.com/docker/docker/api/types/swarm"
)

// Transition is one value a change moved. From is empty on a create, and
// where the value before was never seen.
type Transition struct {
	Field string `json:"field"`
	From  string `json:"from,omitempty"`
	To    string `json:"to"`
}

// The fields a transition can name, in the order an entry lists them.
const (
	TransitionState        = "state"
	TransitionAvailability = "availability"
	TransitionUpdateState  = "update_state"
	TransitionReplicas     = "replicas"
	TransitionImage        = "image"
)

// moved appends field's transition when there is a value to reach and it
// differs from the one before. A value that disappears records nothing.
func moved(transitions []Transition, field, from, to string) []Transition {
	if to == "" || from == to {
		return transitions
	}

	return append(transitions, Transition{Field: field, From: from, To: to})
}

// taskTransitions is what now moved against old, and Docker's error when the
// move reached a failure state. existed false means a create: From is empty.
func taskTransitions(
	old swarm.Task,
	existed bool,
	now swarm.Task,
) (transitions []Transition, failure string) {
	if !existed {
		old = swarm.Task{}
	}

	transitions = moved(nil, TransitionState, string(old.Status.State), string(now.Status.State))
	if len(transitions) > 0 && IsFailureState(now.Status.State) {
		failure = now.Status.Err
	}

	return transitions, failure
}

func nodeTransitions(old swarm.Node, existed bool, now swarm.Node) []Transition {
	if !existed {
		old = swarm.Node{}
	}

	transitions := moved(nil, TransitionState, string(old.Status.State), string(now.Status.State))

	return moved(
		transitions, TransitionAvailability,
		string(old.Spec.Availability), string(now.Spec.Availability),
	)
}

func serviceTransitions(old swarm.Service, existed bool, now swarm.Service) []Transition {
	if !existed {
		old = swarm.Service{}
	}

	transitions := moved(nil, TransitionUpdateState, updateState(old), updateState(now))
	transitions = moved(transitions, TransitionReplicas, replicaCount(old), replicaCount(now))

	return moved(transitions, TransitionImage, serviceImage(old), serviceImage(now))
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
