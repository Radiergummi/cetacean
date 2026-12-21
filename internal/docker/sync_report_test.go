package docker

import (
	"context"
	"testing"
	"time"

	"github.com/docker/docker/api/types/swarm"
	"github.com/radiergummi/cetacean/internal/cache"
)

func TestResourceSyncRecovery(t *testing.T) {
	for _, warm := range []bool{false, true} {
		name := "unknown"
		if warm {
			name = "stale"
		}
		t.Run(name, func(t *testing.T) {
			mc := newMockClient()
			c := cache.New(nil)
			w := NewWatcher(mc, c, "")
			syncAll := func() cache.SyncReport {
				t.Helper()
				if err := w.fullSync(t.Context()); err != nil {
					t.Fatal(err)
				}
				_, r := w.SyncHealth()
				return r
			}
			var before cache.SyncReport
			if warm {
				mc.tasks = []swarm.Task{{ID: "old"}}
				before = syncAll()
			}
			mc.tasks = nil
			for _, kind := range syncedResources[1:] {
				mc.listErrors[kind] = context.DeadlineExceeded
			}
			partial := syncAll()
			if partial.Resources["nodes"].State != "fresh" ||
				!partial.LastComplete.Equal(before.LastComplete) {
				t.Fatalf("partial sweep: %+v", partial)
			}
			for _, kind := range syncedResources[1:] {
				got := partial.Resources[kind]
				if got.State != name || got.LastAttempt.IsZero() ||
					!got.LastSuccess.Equal(before.LastComplete) {
					t.Fatalf("%s: %+v", kind, got)
				}
			}
			if (len(c.ListTasks()) == 1) != warm {
				t.Fatal("failed list changed cached tasks")
			}
			if err := w.reconcileTasks(t.Context(), TaskScope{Service: "s"}); err != nil {
				t.Fatal(err)
			}
			if _, r := w.SyncHealth(); r.Resources["tasks"].State != name {
				t.Fatal("scoped read cleared warning")
			}
			if err := w.reconcileTasks(t.Context(), TaskScope{}); err != nil {
				t.Fatal(err)
			}
			if _, r := w.SyncHealth(); r.Resources["tasks"].State != "fresh" ||
				!r.LastComplete.Equal(before.LastComplete) {
				t.Fatal("task poll should only refresh tasks")
			}
			clear(mc.listErrors)
			recovered := syncAll()
			if !recovered.LastComplete.After(before.LastComplete) || len(c.ListTasks()) != 0 {
				t.Fatal("empty list should be authoritative")
			}
			for _, kind := range syncedResources {
				if recovered.Resources[kind].State != "fresh" ||
					partial.Resources[kind].State == "fresh" && kind != "nodes" {
					t.Fatalf("bad report for %s", kind)
				}
			}
		})
	}
}

func TestObservationBoundary(t *testing.T) {
	w := NewWatcher(newMockClient(), cache.New(nil), "")
	w.startWatching(time.Time{})
	_, first := w.SyncHealth()
	if first.WatchingSince == nil {
		t.Fatal("missing coverage start")
	}
	w.watching.Store(false)
	if _, gap := w.SyncHealth(); gap.WatchingSince != nil {
		t.Fatal("coverage during gap")
	}
	w.startWatching(time.Time{})
	if _, next := w.SyncHealth(); next.WatchingSince == nil ||
		next.WatchingSince == first.WatchingSince {
		t.Fatal("coverage spans disconnect")
	}
}
