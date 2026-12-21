package docker

import (
	"maps"
	"time"

	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/metrics"
)

func initialReport() *cache.SyncReport {
	r := &cache.SyncReport{Resources: make(map[string]cache.ResourceSync, len(syncedResources))}
	for _, name := range syncedResources {
		r.Resources[name] = cache.ResourceSync{State: "unknown"}
	}
	return r
}

// SyncHealth never waits behind Docker I/O. Callers must not mutate the report.
func (w *Watcher) SyncHealth() (bool, cache.SyncReport) {
	report := *w.report.Load()
	if w.Watching() {
		report.WatchingSince = w.watchingSince.Load()
	}
	return w.connected.Load(), report
}

// syncMu serializes writers, including unscoped task polls. Individual
// inspections cannot confirm coverage of a whole resource type.
func (w *Watcher) recordLists(results map[string]bool, at time.Time) {
	r := *w.report.Load()
	r.Resources = maps.Clone(r.Resources)
	complete := len(results) == len(syncedResources)
	for name, ok := range results {
		s := r.Resources[name]
		s.LastAttempt = at
		switch {
		case ok:
			s.State = "fresh"
			s.LastSuccess = at
		case s.LastSuccess.IsZero():
			s.State = "unknown"
		default:
			s.State = "stale"
		}
		r.Resources[name] = s
		metrics.RecordResourceSync(name, at, s.LastSuccess, ok)
		complete = complete && ok
	}
	if complete {
		r.LastComplete = at
		metrics.RecordSyncSuccess(at)
	} else if len(results) == len(syncedResources) {
		metrics.RecordSyncFailure()
	}
	w.report.Store(&r)
}

func (w *Watcher) recordSweep(data cache.FullSyncData, at time.Time) {
	w.recordLists(map[string]bool{
		"nodes": data.HasNodes, "services": data.HasServices, "tasks": data.HasTasks,
		"configs": data.HasConfigs, "secrets": data.HasSecrets,
		"networks": data.HasNetworks, "volumes": data.HasVolumes,
	}, at)
}
