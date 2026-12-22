package cache

import (
	"slices"
	"testing"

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
		existed     bool
		now         swarm.Task
		want        []Transition
		wantFailure string
	}{
		{
			name: "a running task fails",
			old:  taskIn(swarm.TaskStateRunning, ""), existed: true,
			now:         taskIn(swarm.TaskStateFailed, exit),
			want:        []Transition{{Field: TransitionState, From: "running", To: "failed"}},
			wantFailure: exit,
		},
		{
			name: "a failed task's error changes",
			old:  taskIn(swarm.TaskStateFailed, "task: one"), existed: true,
			now: taskIn(swarm.TaskStateFailed, "task: another"),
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
			old:  taskIn(swarm.TaskStateRunning, ""), existed: true,
			now:  taskIn(swarm.TaskStateShutdown, "x"),
			want: []Transition{{Field: TransitionState, From: "running", To: "shutdown"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, failure := taskTransitions(tt.old, tt.existed, tt.now)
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

	got := nodeTransitions(ready, true, nodeIn(swarm.NodeStateDown, swarm.NodeAvailabilityDrain))
	want := []Transition{
		{Field: TransitionState, From: "ready", To: "down"},
		{Field: TransitionAvailability, From: "active", To: "drain"},
	}

	if !slices.Equal(got, want) {
		t.Errorf("transitions = %+v, want %+v", got, want)
	}

	if got := nodeTransitions(ready, true, ready); len(got) != 0 {
		t.Errorf("an unchanged node moved %+v", got)
	}
}

func TestServiceTransitions(t *testing.T) {
	global := swarm.Service{
		ID:   "svc1",
		Spec: swarm.ServiceSpec{Mode: swarm.ServiceMode{Global: &swarm.GlobalService{}}},
	}

	tests := []struct {
		name    string
		old     swarm.Service
		existed bool
		now     swarm.Service
		want    []Transition
	}{
		{
			name: "everything a service can move, in the fixed order",
			old:  replicated(3, "a", ""), existed: true,
			now: replicated(5, "b", swarm.UpdateStateUpdating),
			want: []Transition{
				{Field: TransitionUpdateState, To: "updating"},
				{Field: TransitionReplicas, From: "3", To: "5"},
				{Field: TransitionImage, From: "a", To: "b"},
			},
		},
		{
			name: "a replica count that disappears moves nothing",
			old:  replicated(3, "a", ""), existed: true,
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
			if got := serviceTransitions(tt.old, tt.existed, tt.now); !slices.Equal(got, tt.want) {
				t.Errorf("transitions = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// newest is the entry the cache recorded last.
func newest(t *testing.T, c *Cache) HistoryEntry {
	t.Helper()

	entries := c.History().List(HistoryQuery{Limit: 1})
	if len(entries) != 1 {
		t.Fatalf("history holds %d entries, want one", len(entries))
	}

	return entries[0]
}

func TestSetTask_RecordsTransition(t *testing.T) {
	c := New(nil)

	running := taskIn(swarm.TaskStateRunning, "")
	running.Version.Index = 1
	c.SetTask(running)

	failed := taskIn(swarm.TaskStateFailed, "task: non-zero exit (1)")
	failed.Version.Index = 2
	c.SetTask(failed)

	entry := newest(t, c)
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
	if entry := newest(t, c); !slices.Equal(entry.Transitions, want) {
		t.Errorf("Transitions = %+v, want %+v", entry.Transitions, want)
	}
}

func TestSetService_RecordsScale(t *testing.T) {
	c := New(nil)
	c.SetService(replicated(3, "a", ""))
	c.SetService(replicated(5, "a", ""))

	want := []Transition{{Field: TransitionReplicas, From: "3", To: "5"}}
	if entry := newest(t, c); !slices.Equal(entry.Transitions, want) {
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
			var got []uint64
			for _, e := range h.List(HistoryQuery{Search: tt.search, Limit: 10}) {
				got = append(got, e.ID)
			}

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
		var got []uint64
		for _, e := range h.List(HistoryQuery{Search: search, Limit: 10}) {
			got = append(got, e.ID)
		}

		if !slices.Equal(got, want) {
			t.Errorf("Search %q = %v, want %v", search, got, want)
		}
	}
}
