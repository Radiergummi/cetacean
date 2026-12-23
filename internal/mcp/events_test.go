package mcp

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/docker/docker/api/types/swarm"

	"github.com/radiergummi/cetacean/internal/cache"
)

func eventsCall(t *testing.T, srv *Server, args map[string]any) eventsResult {
	t.Helper()

	body, err := srv.toolGetEvents(context.Background(), toolRequest(t, "get_events", args))
	if err != nil {
		t.Fatalf("toolGetEvents: %v", err)
	}

	var got eventsResult
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	return got
}

// The filter that makes the difference: a restarting service buries every
// other change under task churn, and "what changed about the services?" is
// the question that churn hides.
func TestGetEventsFiltersByType(t *testing.T) {
	c := cache.New(nil)
	c.SetService(swarm.Service{
		ID:   "svc1",
		Spec: swarm.ServiceSpec{Annotations: swarm.Annotations{Name: "web"}},
	})
	for _, id := range []string{"t1", "t2", "t3"} {
		c.SetTask(swarm.Task{ID: id, ServiceID: "svc1", Slot: 1})
	}

	srv := newResourceTestServer(t, c)

	got := eventsCall(t, srv, map[string]any{"types": []any{"service"}})

	if len(got.Entries) != 1 {
		t.Fatalf("entries = %d, want 1 service event", len(got.Entries))
	}
	if got.Entries[0].Type != "service" {
		t.Errorf("type = %q, want service", got.Entries[0].Type)
	}
}

// Task entries carry the name their service gives them, for the same reason
// cetacean://history does: an ID names nothing.
func TestGetEventsNamesTasksAfterTheirService(t *testing.T) {
	c := cache.New(nil)
	c.SetService(swarm.Service{
		ID:   "svc1",
		Spec: swarm.ServiceSpec{Annotations: swarm.Annotations{Name: "demo_flaky"}},
	})
	c.SetTask(swarm.Task{ID: "t1", ServiceID: "svc1", Slot: 3})

	srv := newResourceTestServer(t, c)

	got := eventsCall(t, srv, map[string]any{"types": []any{"task"}})

	if len(got.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(got.Entries))
	}
	if got.Entries[0].Name != "demo_flaky.3" {
		t.Errorf("name = %q, want demo_flaky.3", got.Entries[0].Name)
	}
}

func TestGetEventsSearchFindsATaskByTheNameItsRowShows(t *testing.T) {
	c := cache.New(nil)
	c.SetService(swarm.Service{
		ID:   "svc1",
		Spec: swarm.ServiceSpec{Annotations: swarm.Annotations{Name: "demo_flaky"}},
	})
	c.SetTask(swarm.Task{ID: "t1", ServiceID: "svc1", Slot: 3})

	srv := newResourceTestServer(t, c)

	got := eventsCall(t, srv, map[string]any{"types": []any{"task"}, "search": "demo/flaky.3"})
	if len(got.Entries) != 1 || got.Entries[0].ResourceID != "t1" {
		t.Errorf("entries = %+v, want the task found by its service.slot", got.Entries)
	}
}

// "What broke overnight" is a time question, and answering it was structurally
// impossible while the window was a fixed count of newest entries.
func TestGetEventsFiltersBySince(t *testing.T) {
	c := cache.New(nil)
	c.SetService(swarm.Service{
		ID:   "svc1",
		Spec: swarm.ServiceSpec{Annotations: swarm.Annotations{Name: "web"}},
	})

	srv := newResourceTestServer(t, c)

	// Far in the future: nothing recorded can be newer.
	got := eventsCall(t, srv, map[string]any{"since": "2099-01-01T00:00:00Z"})

	if len(got.Entries) != 0 {
		t.Errorf("entries = %d, want 0 for a since in the future", len(got.Entries))
	}
}

func TestGetEventsRejectsAnUnparseableSince(t *testing.T) {
	srv := newResourceTestServer(t, cache.New(nil))

	_, err := srv.toolGetEvents(
		context.Background(),
		toolRequest(t, "get_events", map[string]any{"since": "yesterday"}),
	)
	if err == nil {
		t.Fatal("expected an error naming the expected time format")
	}
}

// The filters are applied after the ring returns, so the read has to see the
// whole ring. Reading a page of it lets task churn fill the window, so "what
// changed about the services?" comes back empty with truncated: false, about a
// window the caller never asked for.
func TestGetEventsFindsAnEventBuriedUnderTaskChurn(t *testing.T) {
	c := cache.New(nil)
	c.SetService(swarm.Service{
		ID:   "svc1",
		Spec: swarm.ServiceSpec{Annotations: swarm.Annotations{Name: "web"}},
	})

	for range maxEventLimit * 5 {
		c.History().Append(cache.HistoryEntry{
			Type:       cache.EventTask,
			Action:     "update",
			ResourceID: "t1",
			Name:       "web.1",
		})
	}

	got := eventsCall(t, newResourceTestServer(t, c), map[string]any{
		"types": []any{"service"},
	})

	if len(got.Entries) != 1 {
		t.Fatalf("entries = %d, want the one service event under the churn", len(got.Entries))
	}
	if got.Total != 1 {
		t.Errorf("total = %d, want 1", got.Total)
	}
	if got.Truncated {
		t.Error("truncated = true, but the whole answer was returned")
	}
}

// total counts what matched, not what the ring held, and truncated says a page
// was cut — a caller narrowing by time reads both to know whether to narrow
// further.
func TestGetEventsCountsEveryMatchNotJustThePage(t *testing.T) {
	c := cache.New(nil)
	for range 250 {
		c.History().Append(cache.HistoryEntry{
			Type:       cache.EventService,
			Action:     "update",
			ResourceID: "svc1",
			Name:       "web",
		})
	}

	got := eventsCall(t, newResourceTestServer(t, c), map[string]any{
		"limit": float64(10),
	})

	if len(got.Entries) != 10 {
		t.Fatalf("entries = %d, want the requested page of 10", len(got.Entries))
	}
	if got.Total != 250 {
		t.Errorf("total = %d, want every match counted", got.Total)
	}
	if !got.Truncated {
		t.Error("truncated = false, but 240 matches were cut")
	}
}

// A zero limit is how a caller spells "no preference". Reading it as the
// ceiling returns five times the documented default.
func TestGetEventsTreatsAZeroLimitAsTheDefault(t *testing.T) {
	c := cache.New(nil)
	for range defaultEventLimit * 2 {
		c.History().Append(cache.HistoryEntry{
			Type:       cache.EventService,
			Action:     "update",
			ResourceID: "svc1",
			Name:       "web",
		})
	}

	got := eventsCall(t, newResourceTestServer(t, c), map[string]any{"limit": float64(0)})

	if len(got.Entries) != defaultEventLimit {
		t.Errorf("entries = %d, want the default of %d", len(got.Entries), defaultEventLimit)
	}
}

// A resource with a long history must be readable past the per-resource index,
// which holds only 64 entries: answering out of it capped every read at 64 and
// then reported `truncated: false`, telling the caller that was all there was.
func TestGetEventsReadsPastThePerResourceIndex(t *testing.T) {
	const updates = 150

	c := cache.New(nil)
	for i := range updates {
		c.SetService(swarm.Service{
			ID: "svc1",
			Spec: swarm.ServiceSpec{
				Annotations: swarm.Annotations{
					Name:   "web",
					Labels: map[string]string{"generation": strconv.Itoa(i)},
				},
			},
		})
	}

	srv := newResourceTestServer(t, c)

	got := eventsCall(t, srv, map[string]any{"resource": "svc1", "limit": float64(maxEventLimit)})

	if got.Total != updates {
		t.Errorf("total = %d, want %d: the index must not bound the answer", got.Total, updates)
	}
	if len(got.Entries) != updates {
		t.Errorf("entries = %d, want %d", len(got.Entries), updates)
	}
	if got.Truncated {
		t.Error("truncated = true, but every entry was returned")
	}

	for _, e := range got.Entries {
		if e.ResourceID != "svc1" {
			t.Fatalf("entry for %q leaked into a query for svc1", e.ResourceID)
		}
	}
}

// And when the window really does hold more than the caller asked for, it says
// so — the flag has to be computed over everything that matched, not over what
// an index happened to keep.
func TestGetEventsReportsTruncationOverTheWholeResourceHistory(t *testing.T) {
	const updates = 150

	c := cache.New(nil)
	for i := range updates {
		c.SetService(swarm.Service{
			ID: "svc1",
			Spec: swarm.ServiceSpec{
				Annotations: swarm.Annotations{
					Name:   "web",
					Labels: map[string]string{"generation": strconv.Itoa(i)},
				},
			},
		})
	}

	srv := newResourceTestServer(t, c)

	got := eventsCall(t, srv, map[string]any{"resource": "svc1", "limit": float64(10)})

	if !got.Truncated {
		t.Error("truncated = false, but only 10 of 150 entries were returned")
	}
	if got.Total != updates {
		t.Errorf("total = %d, want %d", got.Total, updates)
	}
	if len(got.Entries) != 10 {
		t.Errorf("entries = %d, want the 10 asked for", len(got.Entries))
	}
}

// An agent works from the name the user said. `resource` is an argument, not a
// path, so nothing rewrote it the way the REST canonical redirect does, and a
// name answered with an empty timeline that said nothing about being wrong.
func TestGetEventsAcceptsAResourceName(t *testing.T) {
	c := cache.New(nil)
	c.SetService(swarm.Service{
		ID:   "svc1",
		Spec: swarm.ServiceSpec{Annotations: swarm.Annotations{Name: "shop_web"}},
	})

	srv := newResourceTestServer(t, c)

	for _, identifier := range []string{"svc1", "shop_web"} {
		got := eventsCall(t, srv, map[string]any{
			"types":    []any{"service"},
			"resource": identifier,
		})

		if len(got.Entries) != 1 {
			t.Errorf("resource=%s: entries = %d, want 1", identifier, len(got.Entries))
		}
	}
}

// Without exactly one type there is nothing to scope the lookup by, so only a
// name no other type claims can be answered.
func TestGetEventsResolvesANameAcrossTypesOnlyWhenUnique(t *testing.T) {
	c := cache.New(nil)
	c.SetConfig(swarm.Config{
		ID:   "cfg1",
		Spec: swarm.ConfigSpec{Annotations: swarm.Annotations{Name: "shared"}},
	})
	c.SetSecret(swarm.Secret{
		ID:   "sec1",
		Spec: swarm.SecretSpec{Annotations: swarm.Annotations{Name: "shared"}},
	})
	c.SetNode(swarm.Node{ID: "n1", Description: swarm.NodeDescription{Hostname: "worker-01"}})

	srv := newResourceTestServer(t, c)

	if got := eventsCall(t, srv, map[string]any{"resource": "worker-01"}); len(got.Entries) != 1 {
		t.Errorf("resource=worker-01: entries = %d, want 1", len(got.Entries))
	}

	// A config and a secret both named "shared" answer different questions.
	if got := eventsCall(t, srv, map[string]any{"resource": "shared"}); len(got.Entries) != 0 {
		t.Errorf("resource=shared: entries = %d, want 0", len(got.Entries))
	}

	// Naming the type is what makes it answerable.
	got := eventsCall(t, srv, map[string]any{
		"types":    []any{"secret"},
		"resource": "shared",
	})
	if len(got.Entries) != 1 {
		t.Errorf("resource=shared type=secret: entries = %d, want 1", len(got.Entries))
	}
}

// A gap is a window nobody watched; an agent reading it as a quiet stretch
// would conclude nothing changed. It passes the type filter for that reason.
func TestGetEventsReturnsAGap(t *testing.T) {
	c := cache.New(nil)
	c.SetService(swarm.Service{
		ID:   "svc1",
		Spec: swarm.ServiceSpec{Annotations: swarm.Annotations{Name: "web"}},
	})

	from := time.Date(2026, 10, 30, 13, 0, 0, 0, time.UTC)
	c.History().Append(cache.HistoryEntry{
		Kind: cache.KindGap, Timestamp: from, Until: from.Add(3 * time.Hour),
	})

	got := eventsCall(t, newResourceTestServer(t, c), map[string]any{"types": []any{"service"}})

	if len(got.Entries) != 2 {
		t.Fatalf("entries = %+v, want the gap and the service", got.Entries)
	}

	// Sorted by `at`, and the gap started before the service was created.
	gap := got.Entries[1]
	if gap.Kind != cache.KindGap ||
		gap.At != "2026-10-30T13:00:00.000000000Z" ||
		gap.Until != "2026-10-30T16:00:00.000000000Z" {
		t.Errorf("gap = %+v, want kind gap from 13:00 to 16:00 in the fixed-width format", gap)
	}

	if got.Entries[0].Kind != cache.KindChange || got.Entries[0].Until != "" {
		t.Errorf("change = %+v, want kind change with no until", got.Entries[0])
	}
}

// An agent asking what failed reads it off the entry; "update" alone says nothing.
func TestGetEventsCarriesTransitionsAndTheError(t *testing.T) {
	c := cache.New(nil)
	c.SetTask(swarm.Task{
		ID: "t1", ServiceID: "svc1", Slot: 1,
		Status: swarm.TaskStatus{State: swarm.TaskStateRunning},
	})
	c.SetTask(swarm.Task{
		ID: "t1", ServiceID: "svc1", Slot: 1,
		Status: swarm.TaskStatus{State: swarm.TaskStateFailed, Err: "task: non-zero exit (1)"},
	})

	got := eventsCall(t, newResourceTestServer(t, c), map[string]any{"limit": 1})
	if len(got.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(got.Entries))
	}

	entry := got.Entries[0]
	want := []cache.Transition{{Field: cache.TransitionState, From: "running", To: "failed"}}

	if entry.Message != "update" || !slices.Equal(entry.Transitions, want) {
		t.Errorf("entry = %q %+v, want an update with %+v", entry.Message, entry.Transitions, want)
	}

	if entry.Error != "task: non-zero exit (1)" {
		t.Errorf("error = %q, want Docker's", entry.Error)
	}
}
