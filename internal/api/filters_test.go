package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/radiergummi/cetacean/internal/cluster"
	"github.com/radiergummi/cetacean/internal/query"
)

func TestFilterIndex(t *testing.T) {
	router := newTestRouterWithCache(t, queryCache())

	get := func(path string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		r.Header.Set("Accept", "application/json")

		for pair := range slices.Chunk(header, 2) {
			r.Header.Set(pair[0], pair[1])
		}

		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)

		return w
	}

	w := get("/api/filters")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}

	var body struct {
		Total int `json:"total"`
		Items []struct {
			ID   string `json:"@id"`
			Type string `json:"@type"`
			cluster.CollectionFields
		} `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}

	if len(body.Items) != 9 || body.Total != 9 {
		t.Errorf("%d items of %d, want nine", len(body.Items), body.Total)
	}

	for _, item := range body.Items {
		if item.ID != "/api/filters#"+item.Collection || item.Type != "FilterFields" {
			t.Errorf("%s: @id %q, @type %q", item.Collection, item.ID, item.Type)
		}

		if list := get(item.Path); list.Code != http.StatusOK {
			t.Errorf("%s names %s, which answers %d", item.Collection, item.Path, list.Code)
		}

		if item.Collection != "tasks" {
			continue
		}

		if item.Text == "" {
			t.Error("tasks does not say what a bare word matches")
		}

		for _, field := range item.Fields {
			if field.Name == "state" && (field.Type != "keyword" || len(field.Values) != 15) {
				t.Errorf("state = %+v, want a keyword of fifteen values", field)
			}
		}

		if !slices.ContainsFunc(
			item.Fields,
			func(f query.FieldInfo) bool { return f.Name == "state" },
		) {
			t.Error("tasks has no state field")
		}
	}

	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}

	if again := get("/api/filters", "If-None-Match", etag); again.Code != http.StatusNotModified {
		t.Errorf("conditional request = %d, want 304", again.Code)
	}

	if html := get("/api/filters", "Accept", "text/html"); html.Code != http.StatusNotAcceptable {
		t.Errorf("HTML = %d, want 406", html.Code)
	}
}
