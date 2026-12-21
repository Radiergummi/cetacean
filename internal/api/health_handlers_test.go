package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	json "github.com/goccy/go-json"

	"github.com/radiergummi/cetacean/internal/api/problem"
	"github.com/radiergummi/cetacean/internal/cache"
)

type cancelledResyncer struct{}

func (cancelledResyncer) Resync(ctx context.Context) error { return ctx.Err() }

// A caller that gave up before the shared sync returned must not be told the
// resync failed — the sync is detached and may still succeed for whoever is
// left waiting on it.
func TestHandleResyncIgnoresACancelledCaller(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	req := httptest.NewRequest(http.MethodPost, "/-/resync", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	HandleResync(cancelledResyncer{})(rec, req)

	if rec.Body.Len() != 0 {
		t.Errorf("wrote a response to a cancelled caller: %q", rec.Body.String())
	}
}

type failingResyncer struct{ err error }

func (r failingResyncer) Resync(context.Context) error { return r.err }

func TestHandleResyncAnswersAFailedSweepWithProblemDetails(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"timed out", fmt.Errorf("listing tasks: %w", context.DeadlineExceeded), 504, "ENG005"},
		{"cancelled at shutdown", fmt.Errorf("listing tasks: %w", context.Canceled), 502, "ENG006"},
		{"refused", errors.New("swarm must have a leader"), 502, "ENG006"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "/-/resync", nil)
		rec := httptest.NewRecorder()

		HandleResync(failingResyncer{tc.err})(rec, req)

		var problem problem.Detail
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
			t.Fatalf("%s: body is not JSON: %v", tc.name, err)
		}
		if rec.Code != tc.status || problem.Status != tc.status {
			t.Errorf(
				"%s: status = %d (body %d), want %d",
				tc.name,
				rec.Code,
				problem.Status,
				tc.status,
			)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
			t.Errorf("%s: Content-Type = %q, want application/problem+json", tc.name, ct)
		}
		if !strings.HasSuffix(problem.Type, "/api/errors/"+tc.code) {
			t.Errorf("%s: type = %q, want the %s error", tc.name, problem.Type, tc.code)
		}
		if problem.Detail != tc.err.Error() {
			t.Errorf("%s: detail = %q, want %q", tc.name, problem.Detail, tc.err.Error())
		}
	}
}

type partialHealth struct{}

func (partialHealth) SyncHealth() (bool, cache.SyncReport) {
	return true, cache.SyncReport{Resources: map[string]cache.ResourceSync{
		"tasks": {State: "unknown"},
		"nodes": {State: "fresh", LastAttempt: time.Unix(100, 0), LastSuccess: time.Unix(100, 0)},
	}}
}

func TestHealthPartialSync(t *testing.T) {
	ready := make(chan struct{})
	close(ready)
	h := Handlers{ready: ready, liveness: partialHealth{}}
	w := httptest.NewRecorder()
	h.HandleHealth(w, httptest.NewRequest(http.MethodGet, "/-/health", nil))
	body := w.Body.String()
	if strings.Contains(body, "0001-") || strings.Contains(body, "lastSyncAt") ||
		!strings.Contains(body, `"tasks":{"state":"unknown"}`) ||
		!strings.Contains(body, `"lastSuccess"`) {
		t.Fatal(body)
	}
}

type readinessProbe struct {
	connected bool
	tasks     string
}

func (p *readinessProbe) SyncHealth() (bool, cache.SyncReport) {
	return p.connected, cache.SyncReport{Resources: map[string]cache.ResourceSync{
		"nodes": {State: "fresh"}, "services": {State: "fresh"}, "tasks": {State: p.tasks},
	}}
}

func TestReadinessRecovery(t *testing.T) {
	ch := make(chan struct{})
	p := &readinessProbe{true, "fresh"}
	h := Handlers{ready: ch, liveness: p}
	check := func(want int) {
		t.Helper()
		for path, handler := range map[string]http.HandlerFunc{"/-/ready": h.HandleReady, "/-/health": h.HandleHealth} {
			w := httptest.NewRecorder()
			handler(w, httptest.NewRequest(http.MethodGet, path, nil))
			if path == "/-/health" && w.Code != 200 || path == "/-/ready" && w.Code != want {
				t.Fatalf("%s: %d", path, w.Code)
			}
		}
	}
	check(503)
	close(ch)
	check(200)
	p.tasks = "unknown"
	check(503)
	p.tasks = "fresh"
	p.connected = false
	check(503)
	p.connected = true
	check(200)
}
