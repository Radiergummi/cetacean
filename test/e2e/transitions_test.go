//go:build e2e

package e2e_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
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
	Action      string            `json:"action"`
	Recovered   bool              `json:"recovered"`
	Error       string            `json:"error"`
	Transitions []movedTransition `json:"transitions"`
}

type movedTransition struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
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

	current := inspectService(t, env, service)
	current.Spec.Mode.Replicated.Replicas = &replicas

	if _, err := env.Docker.ServiceUpdate(
		t.Context(), current.ID, current.Version, current.Spec, swarm.ServiceUpdateOptions{},
	); err != nil {
		t.Fatalf("scale %s to %d: %v", service, replicas, err)
	}
}

// changeImage points a service at the same image under another tag, which
// Docker reports as an image change, and returns the references it moved between.
func changeImage(t *testing.T, env *harness.Env, service, tag string) (from, to string) {
	t.Helper()

	current := inspectService(t, env, service)
	from = current.Spec.TaskTemplate.ContainerSpec.Image

	name, _, _ := strings.Cut(from, ":")
	to = name + ":" + tag

	if err := env.Docker.ImageTag(t.Context(), from, to); err != nil {
		t.Fatalf("tag %s as %s: %v", from, to, err)
	}

	current.Spec.TaskTemplate.ContainerSpec.Image = to

	if _, err := env.Docker.ServiceUpdate(
		t.Context(), current.ID, current.Version, current.Spec, swarm.ServiceUpdateOptions{},
	); err != nil {
		t.Fatalf("move %s to %s: %v", service, to, err)
	}

	return from, to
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
				return slices.ContainsFunc(e.Transitions, func(m movedTransition) bool {
					return m.Field == "state" && m.To == "failed"
				})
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
			func(e movedEntry) bool {
				return e.Action == "update" &&
					slices.Contains(e.Transitions, movedTransition{"replicas", "1", "2"})
			},
		)
	})

	t.Run("an_image_change", func(t *testing.T) {
		from, to := changeImage(t, env, service, "moved")

		awaitMoved(t, proc, url.Values{"type": {"service"}, "resourceId": {id}},
			"the image moving from "+from+" to "+to,
			func(e movedEntry) bool {
				return slices.Contains(e.Transitions, movedTransition{"image", from, to})
			})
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
			func(e movedEntry) bool {
				return e.Recovered &&
					slices.Contains(e.Transitions, movedTransition{"replicas", "2", "3"})
			})
	})

	t.Run("a_recovered_image_change", func(t *testing.T) {
		proc.Stop()

		time.Sleep(7 * time.Second)
		from, to := changeImage(t, env, service, "recovered")
		time.Sleep(8 * time.Second)

		proc = start()

		awaitMoved(t, proc, url.Values{"type": {"service"}, "resourceId": {id}},
			"a recovered change with the image moving from "+from+" to "+to,
			func(e movedEntry) bool {
				return e.Recovered &&
					slices.Contains(e.Transitions, movedTransition{"image", from, to})
			})
	})
}
