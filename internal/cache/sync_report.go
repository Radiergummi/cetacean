package cache

import "time"

// ResourceSync describes the last cluster-wide list applied to this cache.
// An absent success means even an empty cache cannot establish a count.
type ResourceSync struct {
	State       string    `json:"state"`
	LastAttempt time.Time `json:"lastAttempt,omitzero"`
	LastSuccess time.Time `json:"lastSuccess,omitzero"`
}

// SyncReport is published as one immutable generation after reconciliation.
type SyncReport struct {
	LastComplete  time.Time
	WatchingSince *time.Time
	Resources     map[string]ResourceSync
}
