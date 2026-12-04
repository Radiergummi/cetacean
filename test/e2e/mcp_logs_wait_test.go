//go:build e2e

package e2e_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/docker/docker/api/types/swarm"
)

// waitedLogs is the part of a get_logs result these tests read.
type waitedLogs struct {
	StructuredContent struct {
		Lines []struct {
			Timestamp string `json:"timestamp"`
			Message   string `json:"message"`
		} `json:"lines"`
		TimedOut bool `json:"timedOut"`
	} `json:"structuredContent"`
}

// The wait has to come back with a line logged after the call started: the
// ticker logs every second, so anything older would mean `since` defaulted to
// something other than now.
func TestMCPGetLogsWaitReturnsTheNextLine(t *testing.T) {
	env, proc := startMCP(t)
	id := deployLogTicker(t, env, proc)
	started := time.Now()

	raw := mcpCall(t, proc, "tools/call", map[string]any{
		"name": "get_logs",
		"arguments": map[string]any{
			"service":  id,
			"contains": "ce2e-tick-",
			"tail":     1,
			"wait":     20,
		},
	})

	var got waitedLogs
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode get_logs: %v", err)
	}

	if got.StructuredContent.TimedOut || len(got.StructuredContent.Lines) == 0 {
		t.Fatalf("result = %+v, want a line before the wait ran out", got.StructuredContent)
	}

	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Errorf("returned after %s, want within a few seconds of the next tick", elapsed)
	}

	stamp, err := time.Parse(time.RFC3339Nano, got.StructuredContent.Lines[0].Timestamp)
	if err != nil {
		t.Fatalf("timestamp: %v", err)
	}

	// The daemon's clock and the test's may disagree by a little.
	if stamp.Before(started.Add(-time.Second)) {
		t.Errorf("line stamped %s, before the call started at %s", stamp, started)
	}
}

// A wait on a service has to see the output of a task that replaced the one
// running when the wait began: following a deploy is what the wait is for.
func TestMCPGetLogsWaitFollowsAcrossARollingUpdate(t *testing.T) {
	env, proc := startMCP(t)
	id := deployLogTicker(t, env, proc)

	const marker = "ce2e-after-update"

	go func() {
		time.Sleep(2 * time.Second)

		svc, _, err := env.Docker.ServiceInspectWithRaw(
			t.Context(), id, swarm.ServiceInspectOptions{},
		)
		if err != nil {
			t.Errorf("inspect: %v", err)

			return
		}

		svc.Spec.TaskTemplate.ContainerSpec.Args = []string{
			`while true; do echo "` + marker + `"; sleep 1; done`,
		}

		if _, err := env.Docker.ServiceUpdate(
			t.Context(), id, svc.Version, svc.Spec, swarm.ServiceUpdateOptions{},
		); err != nil {
			t.Errorf("update: %v", err)
		}
	}()

	raw := mcpCall(t, proc, "tools/call", map[string]any{
		"name": "get_logs",
		"arguments": map[string]any{
			"service":  id,
			"contains": marker,
			"wait":     25,
		},
	})

	var got waitedLogs
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode get_logs: %v", err)
	}

	if got.StructuredContent.TimedOut || len(got.StructuredContent.Lines) == 0 {
		t.Fatalf(
			"result = %+v: the wait did not see the replacement task's output",
			got.StructuredContent,
		)
	}
}
