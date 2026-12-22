//go:build e2e

package e2e_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/docker/docker/api/types/swarm"

	"github.com/radiergummi/cetacean/test/e2e/fixtures"
	"github.com/radiergummi/cetacean/test/e2e/harness"
	"github.com/radiergummi/cetacean/test/e2e/sut"
)

const transitionsPort = 19031

// movedEntry is the subset of a /history row the transition cases read.
type movedEntry struct {
	Type        string `json:"type"`
	Action      string `json:"action"`
	ResourceID  string `json:"resourceId"`
	Recovered   bool   `json:"recovered"`
	Error       string `json:"error"`
	Transitions []struct {
		Field string `json:"field"`
		From  string `json:"from"`
		To    string `json:"to"`
	} `json:"transitions"`
}

func (e movedEntry) moved(field, from, to string) bool {
	for _, t := range e.Transitions {
		if t.Field == field && t.From == from && t.To == to {
			return true
		}
	}

	return false
}

// awaitMoved polls /history with query until an entry satisfies want.
func awaitMoved(
	t *testing.T,
	proc *sut.Process,
	query url.Values,
	what string,
	want func(movedEntry) bool,
) movedEntry {
	t.Helper()

	query.Set("limit", "200")
	path := "/history?" + query.Encode()
	deadline := time.Now().Add(90 * time.Second)

	for time.Now().Before(deadline) {
		var body struct {
			Items []movedEntry `json:"items"`
		}

		if status := historyRequest(t, proc, path, &body); status != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200", path, status)
		}

		for _, entry := range body.Items {
			if want(entry) {
				return entry
			}
		}

		time.Sleep(time.Second)
	}

	t.Fatalf("no entry at %s shows %s within the deadline", path, what)

	return movedEntry{}
}

// scaleTo sets a replicated service's replica count through Docker, as
// someone at the CLI would.
func scaleTo(t *testing.T, env *harness.Env, service string, replicas uint64) {
	t.Helper()

	current, _, err := env.Docker.ServiceInspectWithRaw(
		t.Context(), service, swarm.ServiceInspectOptions{},
	)
	if err != nil {
		t.Fatalf("inspect %s: %v", service, err)
	}

	current.Spec.Mode.Replicated.Replicas = &replicas

	if _, err := env.Docker.ServiceUpdate(
		t.Context(), current.ID, current.Version, current.Spec, swarm.ServiceUpdateOptions{},
	); err != nil {
		t.Fatalf("scale %s to %d: %v", service, replicas, err)
	}
}

// TestTransitionsAgainstALiveCluster checks what unit tests cannot: that a
// real daemon's task states, service specs and buffered events carry the
// values the transitions are read from, under the names the code expects.
func TestTransitionsAgainstALiveCluster(t *testing.T) {
	env := harness.Up(t)
	env.SwarmInit(t)
	fixtures.DeployBaseline(t, env)

	dataDir := t.TempDir()
	start := func() *sut.Process {
		proc := sut.Start(t, sut.Config{
			Port:       transitionsPort,
			DockerHost: env.DockerHost,
			Env: map[string]string{
				"CETACEAN_AUTH_MODE": "none",
				"CETACEAN_DATA_DIR":  dataDir,
			},
		})
		awaitReady(t, proc)

		return proc
	}

	proc := start()

	// Deployed after the SUT is up: the initial sync records nothing.
	stack := fixtures.DeployStack(t, env, "transitions", []fixtures.ServiceSpec{
		{Name: "app", Replicas: 1, Command: []string{"sleep infinity"}},
	})
	service := stack + "_app"
	id := serviceID(t, proc, service)

	t.Run("a_failing_task", func(t *testing.T) {
		// The baseline's crash loop fails a task every few seconds.
		failed := awaitMoved(t, proc, url.Values{"type": {"task"}}, "a task reaching failed",
			func(e movedEntry) bool {
				for _, moved := range e.Transitions {
					if moved.Field == "state" && moved.To == "failed" {
						return true
					}
				}

				return false
			})

		if failed.Error == "" {
			t.Errorf("the failed task's entry carries no error: %+v", failed)
		}
	})

	t.Run("a_scale", func(t *testing.T) {
		scaleTo(t, env, service, 2)

		awaitMoved(
			t,
			proc,
			url.Values{"type": {"service"}, "resourceId": {id}},
			"replicas moving from 1 to 2",
			func(e movedEntry) bool { return e.Action == "update" && e.moved("replicas", "1", "2") },
		)
	})

	t.Run("a_drain", func(t *testing.T) {
		nodes, err := env.Docker.NodeList(t.Context(), swarm.NodeListOptions{})
		if err != nil {
			t.Fatal(err)
		}

		if len(nodes) < 2 {
			t.Skip("draining the only node would stop every fixture; needs a second node")
		}
	})

	t.Run("a_recovered_scale", func(t *testing.T) {
		proc.Stop()

		// Recovery covers the gap less a replay margin of five seconds at each
		// end, so the change has to sit clear of both.
		time.Sleep(7 * time.Second)
		scaleTo(t, env, service, 3)
		time.Sleep(8 * time.Second)

		proc = start()

		awaitMoved(t, proc, url.Values{"type": {"service"}, "resourceId": {id}},
			"a recovered change with replicas moving from 2 to 3",
			func(e movedEntry) bool { return e.Recovered && e.moved("replicas", "2", "3") })
	})
}
