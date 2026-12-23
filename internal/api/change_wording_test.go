package api

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/radiergummi/cetacean/internal/cache"
)

// The dashboard's wording reads the same file, so the two cannot drift.
func TestTransitionHeadline(t *testing.T) {
	body, err := os.ReadFile("testdata/change-wording.json")
	if err != nil {
		t.Fatal(err)
	}

	var cases []struct {
		Name     string             `json:"name"`
		Entry    cache.HistoryEntry `json:"entry"`
		Headline string             `json:"headline"`
	}
	if err := json.Unmarshal(body, &cases); err != nil {
		t.Fatal(err)
	}

	if len(cases) == 0 {
		t.Fatal("no cases")
	}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if got := transitionHeadline(c.Entry); got != c.Headline {
				t.Errorf("transitionHeadline = %q, want %q", got, c.Headline)
			}
		})
	}
}

func failedTask(failure string) cache.HistoryEntry {
	return cache.HistoryEntry{
		ID: 7, Kind: cache.KindChange, Timestamp: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC),
		Type: cache.EventTask, Action: "update", ResourceID: "task1", Name: "web.1",
		Transitions: []cache.Transition{
			{Field: cache.TransitionState, From: "running", To: "failed"},
		},
		Error: failure,
	}
}

func TestTransitionTitle_LeavesTheErrorOut(t *testing.T) {
	if got := transitionTitle(failedTask("task: non-zero exit (1)")); got != "Failed" {
		t.Errorf("transitionTitle = %q, want %q", got, "Failed")
	}
}

func TestHistoryFeedTitle_Transition(t *testing.T) {
	req := httptest.NewRequest("GET", "/history", nil)
	entries := historyToFeedEntries(
		req,
		"i",
		[]cache.HistoryEntry{failedTask("task: non-zero exit (1)")},
	)

	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}

	if want := "Failed: task web.1"; entries[0].Title != want {
		t.Errorf("title = %q, want %q", entries[0].Title, want)
	}

	if !strings.Contains(entries[0].ContentHTML, "Failed: non-zero exit (1)") {
		t.Errorf("content = %q, want the headline with Docker's error", entries[0].ContentHTML)
	}
}

// The task poll is how a crash loop on a worker is seen at all: a replacement
// that died between two polls arrives as a create.
func TestHistoryFeedTitle_ATaskFirstSeenFailed(t *testing.T) {
	seen := failedTask("task: non-zero exit (1)")
	seen.Action = "create"
	seen.Transitions = []cache.Transition{{Field: cache.TransitionState, To: "failed"}}

	req := httptest.NewRequest("GET", "/history", nil)
	entries := historyToFeedEntries(req, "i", []cache.HistoryEntry{seen})

	if want := "Failed: task web.1"; entries[0].Title != want {
		t.Errorf("title = %q, want %q", entries[0].Title, want)
	}

	if !strings.Contains(entries[0].ContentHTML, "non-zero exit (1)") {
		t.Errorf("content = %q, want Docker's error", entries[0].ContentHTML)
	}
}

func TestHistoryFeedContent_EscapesError(t *testing.T) {
	got := historyEntryHTML(failedTask("task: <script>alert(1)</script>"), "")

	if strings.Contains(got, "<script>") || !strings.Contains(got, "&lt;script&gt;") {
		t.Errorf("unescaped error in feed HTML: %s", got)
	}
}

func TestHistoryCSV_Transitions(t *testing.T) {
	scaled := cache.HistoryEntry{
		ID: 8, Kind: cache.KindChange, Type: cache.EventService, Action: "update",
		ResourceID: "svc1", Name: "web",
		Transitions: []cache.Transition{
			{Field: cache.TransitionReplicas, From: "3", To: "5"},
			{Field: cache.TransitionImage, From: "a", To: "b"},
		},
	}
	created := cache.HistoryEntry{
		ID: 9, Kind: cache.KindChange, Type: cache.EventTask, Action: "create",
		ResourceID: "task2", Name: "web.2",
		Transitions: []cache.Transition{{Field: cache.TransitionState, To: "new"}},
	}
	awkward := failedTask("task: exited, badly\nand twice")

	records := csvRecords(t, string(renderCSV(csvTableForHistory(
		[]cache.HistoryEntry{scaled, created, awkward},
	))))

	header := records[0]
	if n := len(header); !slices.Equal(header[n-4:], []string{
		"recovered", "recoveredFrom", "transitions", "error",
	}) {
		t.Errorf("header ends %v, want recovered, recoveredFrom, transitions, error", header[n-4:])
	}

	if slices.Contains(header, "summary") {
		t.Error("the header still has summary")
	}

	last := len(header) - 1
	if got, want := records[1][last-1], "replicas: 3 -> 5; image: a -> b"; got != want {
		t.Errorf("transitions cell = %q, want %q", got, want)
	}

	if got, want := records[2][last-1], "state: new"; got != want {
		t.Errorf("a transition without a from = %q, want %q", got, want)
	}

	if got, want := records[3][last], "task: exited, badly\nand twice"; got != want {
		t.Errorf("error cell = %q, want it whole, as one cell: %q", got, want)
	}
}
