package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeEngine struct{}

func (fakeEngine) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: 200,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(r.URL.RequestURI())),
	}, nil
}

func TestObserver(t *testing.T) {
	handler := observer(fakeEngine{})
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"HEAD", "/_ping", 200}, {"GET", "/v1.48/services/abc", 200}, {"GET", "/v1.48/events?since=123", 200},
		{"POST", "/v1.48/services/create", 403}, {"DELETE", "/services/abc", 403}, {"PUT", "/nodes/abc", 403},
		{"GET", "/swarm", 403}, {"GET", "/containers/abc/archive", 403}, {"GET", "/services/../swarm", 403},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.want || tc.want == 200 && w.Body.String() != tc.path {
			t.Errorf("%v: %d %q", tc, w.Code, w.Body.String())
		}
	}
}

type streamTransport struct{ body io.ReadCloser }

func (s streamTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: s.body}, nil
}

func TestEventStreamBeforeEOF(t *testing.T) {
	r, w := io.Pipe()
	server := httptest.NewServer(observer(streamTransport{r}))
	defer server.Close()
	defer w.Close()
	go func() { _, _ = io.WriteString(w, "event") }()
	client := http.Client{Timeout: 3 * time.Second}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != "event" {
		t.Fatal(err, string(buf))
	}
}
