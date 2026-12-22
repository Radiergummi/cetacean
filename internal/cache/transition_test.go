package cache

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/docker/docker/api/types/swarm"
)

func taskIn(state swarm.TaskState, failure string) swarm.Task {
	return swarm.Task{
		ID:        "task1",
		ServiceID: "svc1",
		Status:    swarm.TaskStatus{State: state, Err: failure},
	}
}

func nodeIn(state swarm.NodeState, availability swarm.NodeAvailability) swarm.Node {
	return swarm.Node{
		ID:     "node1",
		Status: swarm.NodeStatus{State: state},
		Spec:   swarm.NodeSpec{Availability: availability},
	}
}

func replicated(replicas uint64, image string, update swarm.UpdateState) swarm.Service {
	s := swarm.Service{
		ID: "svc1",
		Spec: swarm.ServiceSpec{
			Mode: swarm.ServiceMode{Replicated: &swarm.ReplicatedService{Replicas: &replicas}},
			TaskTemplate: swarm.TaskSpec{
				ContainerSpec: &swarm.ContainerSpec{Image: image},
			},
		},
	}
	if update != "" {
		s.UpdateStatus = &swarm.UpdateStatus{State: update}
	}

	return s
}

func TestTaskTransitions(t *testing.T) {
	const exit = "task: non-zero exit (1)"

	tests := []struct {
		name        string
		old         swarm.Task
		now         swarm.Task
		want        []Transition
		wantFailure string
	}{
		{
			name:        "a running task fails",
			old:         taskIn(swarm.TaskStateRunning, ""),
			now:         taskIn(swarm.TaskStateFailed, exit),
			want:        []Transition{{Field: TransitionState, From: "running", To: "failed"}},
			wantFailure: exit,
		},
		{
			name: "a failed task's error changes",
			old:  taskIn(swarm.TaskStateFailed, "task: one"),
			now:  taskIn(swarm.TaskStateFailed, "task: another"),
		},
		{
			name:        "a task first seen failed",
			now:         taskIn(swarm.TaskStateFailed, exit),
			want:        []Transition{{Field: TransitionState, To: "failed"}},
			wantFailure: exit,
		},
		{
			name: "a task first seen new",
			now:  taskIn(swarm.TaskStateNew, ""),
			want: []Transition{{Field: TransitionState, To: "new"}},
		},
		{
			name: "a shutdown is not a failure",
			old:  taskIn(swarm.TaskStateRunning, ""),
			now:  taskIn(swarm.TaskStateShutdown, "x"),
			want: []Transition{{Field: TransitionState, From: "running", To: "shutdown"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, failure := taskTransitions(tt.old, tt.now)
			if !slices.Equal(got, tt.want) {
				t.Errorf("transitions = %+v, want %+v", got, tt.want)
			}

			if failure != tt.wantFailure {
				t.Errorf("failure = %q, want %q", failure, tt.wantFailure)
			}
		})
	}
}

func TestNodeTransitions(t *testing.T) {
	ready := nodeIn(swarm.NodeStateReady, swarm.NodeAvailabilityActive)

	got := nodeTransitions(ready, nodeIn(swarm.NodeStateDown, swarm.NodeAvailabilityDrain))
	want := []Transition{
		{Field: TransitionState, From: "ready", To: "down"},
		{Field: TransitionAvailability, From: "active", To: "drain"},
	}

	if !slices.Equal(got, want) {
		t.Errorf("transitions = %+v, want %+v", got, want)
	}

	if got := nodeTransitions(ready, ready); len(got) != 0 {
		t.Errorf("an unchanged node moved %+v", got)
	}
}

func TestServiceTransitions(t *testing.T) {
	global := swarm.Service{
		ID:   "svc1",
		Spec: swarm.ServiceSpec{Mode: swarm.ServiceMode{Global: &swarm.GlobalService{}}},
	}

	tests := []struct {
		name string
		old  swarm.Service
		now  swarm.Service
		want []Transition
	}{
		{
			name: "everything a service can move, in the fixed order",
			old:  replicated(3, "a", ""),
			now:  replicated(5, "b", swarm.UpdateStateUpdating),
			want: []Transition{
				{Field: TransitionUpdateState, To: "updating"},
				{Field: TransitionReplicas, From: "3", To: "5"},
				{Field: TransitionImage, From: "a", To: "b"},
			},
		},
		{
			name: "a replica count that disappears moves nothing",
			old:  replicated(3, "a", ""),
			now: func() swarm.Service {
				s := replicated(3, "a", "")
				s.Spec.Mode = global.Spec.Mode

				return s
			}(),
		},
		{
			name: "a global service with no container spec and no update status",
			now:  global,
		},
		{
			name: "a service first seen",
			now:  replicated(2, "a", ""),
			want: []Transition{
				{Field: TransitionReplicas, To: "2"},
				{Field: TransitionImage, To: "a"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := serviceTransitions(tt.old, tt.now); !slices.Equal(got, tt.want) {
				t.Errorf("transitions = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestSetTask_RecordsTransition(t *testing.T) {
	c := New(nil)

	running := taskIn(swarm.TaskStateRunning, "")
	running.Version.Index = 1
	c.SetTask(running)

	failed := taskIn(swarm.TaskStateFailed, "task: non-zero exit (1)")
	failed.Version.Index = 2
	c.SetTask(failed)

	entry := newestEntry(t, c)
	want := []Transition{{Field: TransitionState, From: "running", To: "failed"}}

	if entry.Action != "update" || !slices.Equal(entry.Transitions, want) {
		t.Errorf("entry = %s %+v, want an update with %+v", entry.Action, entry.Transitions, want)
	}

	if entry.Error != "task: non-zero exit (1)" {
		t.Errorf("Error = %q, want Docker's", entry.Error)
	}
}

func TestSetNode_RecordsTransition(t *testing.T) {
	c := New(nil)
	c.SetNode(nodeIn(swarm.NodeStateReady, swarm.NodeAvailabilityActive))
	c.SetNode(nodeIn(swarm.NodeStateReady, swarm.NodeAvailabilityDrain))

	want := []Transition{{Field: TransitionAvailability, From: "active", To: "drain"}}
	if entry := newestEntry(t, c); !slices.Equal(entry.Transitions, want) {
		t.Errorf("Transitions = %+v, want %+v", entry.Transitions, want)
	}
}

func TestSetService_RecordsScale(t *testing.T) {
	c := New(nil)
	c.SetService(replicated(3, "a", ""))
	c.SetService(replicated(5, "a", ""))

	want := []Transition{{Field: TransitionReplicas, From: "3", To: "5"}}
	if entry := newestEntry(t, c); !slices.Equal(entry.Transitions, want) {
		t.Errorf("Transitions = %+v, want %+v", entry.Transitions, want)
	}
}

func TestHistorySearch_Transitions(t *testing.T) {
	h := NewHistory(10)
	drained := h.Append(HistoryEntry{
		Kind: KindChange, Type: EventNode, Action: "update", ResourceID: "node1", Name: "worker-1",
		Transitions: []Transition{{Field: TransitionAvailability, From: "active", To: "drain"}},
	})
	failed := h.Append(HistoryEntry{
		Kind: KindChange, Type: EventTask, Action: "update", ResourceID: "task1", Name: "task1",
		Transitions: []Transition{{Field: TransitionState, From: "running", To: "failed"}},
		Error:       "task: non-zero exit (1)",
	})
	h.Append(HistoryEntry{
		Kind: KindChange, Type: EventService, Action: "update", ResourceID: "svc1", Name: "web",
	})

	tests := []struct {
		search string
		want   []uint64
	}{
		{"drain", []uint64{drained}},
		{"drained", nil},
		{"FAILED", []uint64{failed}},
		{"exit", []uint64{failed}},
		{"active", []uint64{drained}},
		{"worker drain", []uint64{drained}},
	}

	for _, tt := range tests {
		t.Run(tt.search, func(t *testing.T) {
			got := entryIDs(h.List(HistoryQuery{Search: tt.search, Limit: 10}))

			if !slices.Equal(got, tt.want) {
				t.Errorf("Search %q = %v, want %v", tt.search, got, tt.want)
			}
		})
	}
}

// A digest is 64 hex characters: matched by substring, a short word such as
// "db" would find one service entry in five.
func TestHistorySearch_LeavesAnImagesDigestOut(t *testing.T) {
	h := NewHistory(10)
	deployed := h.Append(HistoryEntry{
		Kind: KindChange, Type: EventService, Action: "update", ResourceID: "svc1", Name: "web",
		Transitions: []Transition{{
			Field: TransitionImage,
			From:  "nginx:1.27@sha256:00db00aa",
			To:    "nginx:1.28@sha256:11db11bb",
		}},
	})

	for search, want := range map[string][]uint64{
		"db":         nil,
		"sha256":     nil,
		"nginx:1.28": {deployed},
		"1.27":       {deployed},
	} {
		got := entryIDs(h.List(HistoryQuery{Search: search, Limit: 10}))

		if !slices.Equal(got, want) {
			t.Errorf("Search %q = %v, want %v", search, got, want)
		}
	}
}

// The task poll can meet a task only after it died, so the failure arrives
// as the task's first entry.
func TestSetTask_ATaskFirstSeenFailedIsACreate(t *testing.T) {
	c := New(nil)
	c.SetTask(taskIn(swarm.TaskStateFailed, "task: non-zero exit (1)"))

	entry := newestEntry(t, c)
	want := []Transition{{Field: TransitionState, To: "failed"}}

	if entry.Action != "create" || !slices.Equal(entry.Transitions, want) {
		t.Errorf("entry = %s %+v, want a create with %+v", entry.Action, entry.Transitions, want)
	}

	if entry.Error != "task: non-zero exit (1)" || !entry.ReachedFailure() {
		t.Errorf("entry = %+v, want Docker's error and a failure", entry)
	}
}

func TestSetNode_ANodeFirstSeenRecordsWhereItStands(t *testing.T) {
	c := New(nil)
	c.SetNode(nodeIn(swarm.NodeStateReady, swarm.NodeAvailabilityActive))

	want := []Transition{
		{Field: TransitionState, To: "ready"},
		{Field: TransitionAvailability, To: "active"},
	}
	if entry := newestEntry(
		t,
		c,
	); entry.Action != "create" ||
		!slices.Equal(entry.Transitions, want) {
		t.Errorf("entry = %s %+v, want a create with %+v", entry.Action, entry.Transitions, want)
	}
}

// Docker's error is free text of any length, and every failure in a crash
// loop carries one into the ring, the database and each response.
func TestTaskTransitions_CutsALongError(t *testing.T) {
	long := "task: " + strings.Repeat("ü", 5000)

	_, failure := taskTransitions(
		taskIn(swarm.TaskStateRunning, ""), taskIn(swarm.TaskStateFailed, long),
	)

	if got := utf8.RuneCountInString(failure); got != MaxErrorLength {
		t.Fatalf("error holds %d characters, want %d", got, MaxErrorLength)
	}

	if !utf8.ValidString(failure) || !strings.HasSuffix(failure, "…") {
		t.Errorf("error ends %q, want whole characters and an ellipsis", failure[len(failure)-8:])
	}

	short := "task: non-zero exit (1)"
	if _, failure := taskTransitions(
		taskIn(swarm.TaskStateRunning, ""), taskIn(swarm.TaskStateFailed, short),
	); failure != short {
		t.Errorf("a short error = %q, want it untouched", failure)
	}
}
