package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/docker"
)

// liveLogStreamer serves a fixed backlog to a one-shot read and a pipe to a
// follow, which the test writes frames into while the call is waiting.
type liveLogStreamer struct {
	backlog       []byte
	followBacklog []byte

	mu      sync.Mutex
	follows int
	writer  *io.PipeWriter
	opened  chan struct{}
	closed  chan struct{}
}

func newLiveLogStreamer() *liveLogStreamer {
	return &liveLogStreamer{opened: make(chan struct{}), closed: make(chan struct{})}
}

func (f *liveLogStreamer) Logs(
	ctx context.Context,
	_ docker.LogKind,
	_, _ string,
	follow bool,
	_, _ string,
) (io.ReadCloser, error) {
	if !follow {
		return io.NopCloser(bytes.NewReader(f.backlog)), nil
	}

	reader, writer := io.Pipe()

	f.mu.Lock()
	f.follows++
	f.writer = writer
	f.mu.Unlock()

	go func() {
		if len(f.followBacklog) > 0 {
			_, _ = writer.Write(f.followBacklog)
		}

		close(f.opened)
	}()

	go func() {
		<-ctx.Done()
		_ = reader.Close()
		close(f.closed)
	}()

	return reader, nil
}

func (f *liveLogStreamer) write(t *testing.T, payload string) {
	t.Helper()

	select {
	case <-f.opened:
	case <-time.After(5 * time.Second):
		t.Error("follow never opened")

		return
	}

	f.mu.Lock()
	writer := f.writer
	f.mu.Unlock()

	if _, err := writer.Write(buildLogFrame(1, payload)); err != nil {
		t.Errorf("write: %v", err)
	}
}

func (f *liveLogStreamer) end(t *testing.T) {
	t.Helper()

	<-f.opened

	f.mu.Lock()
	defer f.mu.Unlock()

	_ = f.writer.Close()
}

func stampAt(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
}

func callGetLogs(
	t *testing.T,
	ctx context.Context,
	srv *Server,
	args map[string]any,
) (LogResourceResponse, error) {
	t.Helper()

	td, ok := srv.findTool("get_logs")
	if !ok {
		t.Fatal("get_logs not registered")
	}

	out, err := td.handler(ctx, newCallToolRequest("get_logs", args))
	if err != nil {
		return LogResourceResponse{}, err
	}

	var resp LogResourceResponse
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("unmarshal: %v: %s", err, out)
	}

	return resp, nil
}

func TestGetLogsWaitReturnsExistingMatchAtOnce(t *testing.T) {
	since := time.Now().Add(-time.Minute)
	streamer := newLiveLogStreamer()
	streamer.backlog = buildLogFrame(1, stampAt(since.Add(time.Second))+" ready\n")
	srv := newLogTestServer(t, cache.New(nil), streamer)

	resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"service": "svc1",
		"since":   stampAt(since),
		"wait":    float64(30),
	})
	if err != nil {
		t.Fatalf("get_logs: %v", err)
	}

	if len(resp.Lines) != 1 || resp.TimedOut {
		t.Fatalf("lines = %d, timedOut = %v; want 1, false", len(resp.Lines), resp.TimedOut)
	}

	if streamer.follows != 0 {
		t.Errorf("follows = %d, want 0", streamer.follows)
	}
}

func TestGetLogsWaitBlocksUntilAMatchArrives(t *testing.T) {
	streamer := newLiveLogStreamer()
	srv := newLogTestServer(t, cache.New(nil), streamer)

	matchStamp := stampAt(time.Now().Add(time.Second))

	go func() {
		time.Sleep(200 * time.Millisecond)
		streamer.write(t, stampAt(time.Now().Add(500*time.Millisecond))+" importing\n")
		streamer.write(t, matchStamp+" import done\n")
	}()

	resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"service":  "svc1",
		"contains": "done",
		"wait":     float64(30),
	})
	if err != nil {
		t.Fatalf("get_logs: %v", err)
	}

	if len(resp.Lines) != 1 || resp.Lines[0].Message != "import done" {
		t.Fatalf("lines = %+v, want only the matching line", resp.Lines)
	}

	if resp.TimedOut {
		t.Error("timedOut = true, want false")
	}

	if resp.Cursor != matchStamp {
		t.Errorf("cursor = %q, want %q", resp.Cursor, matchStamp)
	}
}

func TestGetLogsWaitBatchesABurst(t *testing.T) {
	streamer := newLiveLogStreamer()
	srv := newLogTestServer(t, cache.New(nil), streamer)

	go func() {
		for i := range 3 {
			streamer.write(
				t,
				stampAt(time.Now().Add(time.Second))+" burst "+string(rune('a'+i))+"\n",
			)
			time.Sleep(100 * time.Millisecond)
		}
	}()

	resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"service": "svc1",
		"wait":    float64(30),
	})
	if err != nil {
		t.Fatalf("get_logs: %v", err)
	}

	if len(resp.Lines) != 3 {
		t.Fatalf("lines = %d, want the whole burst of 3", len(resp.Lines))
	}
}

func TestGetLogsWaitTimesOut(t *testing.T) {
	streamer := newLiveLogStreamer()
	srv := newLogTestServer(t, cache.New(nil), streamer)

	started := time.Now()

	resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"service": "svc1",
		"wait":    float64(1),
	})
	if err != nil {
		t.Fatalf("get_logs: %v", err)
	}

	if len(resp.Lines) != 0 || !resp.TimedOut {
		t.Fatalf("lines = %d, timedOut = %v; want 0, true", len(resp.Lines), resp.TimedOut)
	}

	cursor, err := time.Parse(time.RFC3339Nano, resp.Cursor)
	if err != nil {
		t.Fatalf("cursor %q is not a timestamp: %v", resp.Cursor, err)
	}

	if cursor.Sub(started).Abs() > time.Second {
		t.Errorf("cursor = %s, want the moment of the call (%s)", cursor, started)
	}
}

func TestGetLogsWaitResolvesARelativeSince(t *testing.T) {
	streamer := newLiveLogStreamer()
	srv := newLogTestServer(t, cache.New(nil), streamer)

	want := time.Now().Add(-5 * time.Minute)

	resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"service": "svc1",
		"since":   "5m",
		"wait":    float64(1),
	})
	if err != nil {
		t.Fatalf("get_logs: %v", err)
	}

	cursor, err := time.Parse(time.RFC3339Nano, resp.Cursor)
	if err != nil {
		t.Fatalf("cursor %q is not a timestamp: %v", resp.Cursor, err)
	}

	if cursor.Sub(want).Abs() > time.Second {
		t.Errorf("cursor = %s, want about %s", cursor, want)
	}
}

func TestGetLogsWaitDefaultsSinceToNow(t *testing.T) {
	streamer := newLiveLogStreamer()
	streamer.followBacklog = buildLogFrame(1, stampAt(time.Now().Add(-time.Minute))+" old error\n")
	srv := newLogTestServer(t, cache.New(nil), streamer)

	resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"service": "svc1",
		"wait":    float64(1),
	})
	if err != nil {
		t.Fatalf("get_logs: %v", err)
	}

	if len(resp.Lines) != 0 || !resp.TimedOut {
		t.Fatalf("lines = %+v, timedOut = %v; want none, true", resp.Lines, resp.TimedOut)
	}
}

func TestGetLogsWaitKeepsALineFromTheGap(t *testing.T) {
	since := time.Now().Add(-10 * time.Second)
	streamer := newLiveLogStreamer()
	streamer.followBacklog = buildLogFrame(1, stampAt(since.Add(5*time.Second))+" in the gap\n")
	srv := newLogTestServer(t, cache.New(nil), streamer)

	resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"service": "svc1",
		"since":   stampAt(since),
		"wait":    float64(5),
	})
	if err != nil {
		t.Fatalf("get_logs: %v", err)
	}

	if len(resp.Lines) != 1 || resp.Lines[0].Message != "in the gap" {
		t.Fatalf("lines = %+v, want the line from the gap", resp.Lines)
	}
}

func TestGetLogsWaitEndsWhenTheStreamEnds(t *testing.T) {
	streamer := newLiveLogStreamer()
	srv := newLogTestServer(t, cache.New(nil), streamer)

	go func() {
		time.Sleep(200 * time.Millisecond)
		streamer.end(t)
	}()

	started := time.Now()

	resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"service": "svc1",
		"wait":    float64(30),
	})
	if err != nil {
		t.Fatalf("get_logs: %v", err)
	}

	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("returned after %s, want soon after the stream ended", elapsed)
	}

	if resp.TimedOut || resp.Note == "" {
		t.Errorf("timedOut = %v, note = %q; want false and a note", resp.TimedOut, resp.Note)
	}
}

func TestGetLogsWaitStopsOnCancel(t *testing.T) {
	streamer := newLiveLogStreamer()
	srv := newLogTestServer(t, cache.New(nil), streamer)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cancelled := make(chan time.Time, 1)

	go func() {
		<-streamer.opened
		cancelled <- time.Now()
		cancel()
	}()

	_, _ = callGetLogs(t, ctx, srv, map[string]any{
		"service": "svc1",
		"wait":    float64(30),
	})

	if elapsed := time.Since(<-cancelled); elapsed > 500*time.Millisecond {
		t.Errorf("returned %s after the cancel, want within 500ms", elapsed)
	}

	select {
	case <-streamer.closed:
	case <-time.After(time.Second):
		t.Error("the follow stream was not closed")
	}
}

func TestGetLogsWaitRefusesCluster(t *testing.T) {
	srv := newLogTestServer(t, cache.New(nil), newLiveLogStreamer())

	_, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"cluster": true,
		"wait":    float64(5),
	})
	if err == nil {
		t.Fatal("expected an error")
	}

	if !strings.Contains(err.Error(), "wait") || !strings.Contains(err.Error(), "cluster") {
		t.Errorf("error = %q, want it to name `wait` and `cluster`", err)
	}
}

func TestGetLogsWaitIsCapped(t *testing.T) {
	streamer := newLiveLogStreamer()
	streamer.backlog = buildLogFrame(1, stampAt(time.Now())+" hello\n")
	srv := newLogTestServer(t, cache.New(nil), streamer)

	for range maxConcurrentLogWaits {
		srv.logWaits <- struct{}{}
	}

	_, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"service": "svc1",
		"wait":    float64(5),
	})
	if err == nil || !strings.Contains(err.Error(), "16") {
		t.Fatalf("error = %v, want a refusal naming the limit of 16", err)
	}

	if _, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"service": "svc1",
	}); err != nil {
		t.Errorf("a plain read was refused: %v", err)
	}
}

func TestLogWaitClamps(t *testing.T) {
	for _, tc := range []struct {
		wait any
		want time.Duration
	}{
		{float64(0), 0},
		{float64(-1), 0},
		{float64(30), 30 * time.Second},
		{float64(900), 300 * time.Second},
	} {
		got := logWait(newCallToolRequest("get_logs", map[string]any{"wait": tc.wait}))
		if got != tc.want {
			t.Errorf("logWait(%v) = %s, want %s", tc.wait, got, tc.want)
		}
	}
}

// stackLogStreamer routes each service's reads to its own live streamer, and
// fails every read of a service named in fail.
type stackLogStreamer struct {
	streams map[string]*liveLogStreamer
	fail    map[string]bool
}

func (f *stackLogStreamer) Logs(
	ctx context.Context,
	kind docker.LogKind,
	id, tail string,
	follow bool,
	since, until string,
) (io.ReadCloser, error) {
	if f.fail[id] {
		return nil, errors.New("no such service")
	}

	return f.streams[id].Logs(ctx, kind, id, tail, follow, since, until)
}

func newStackWaitServer(t *testing.T, fail ...string) (*Server, map[string]*liveLogStreamer) {
	t.Helper()

	c := cache.New(nil)
	streams := map[string]*liveLogStreamer{}
	failing := map[string]bool{}

	for _, id := range []string{"svca", "svcb"} {
		c.SetService(stackService(id, "demo_"+id, "demo"))
		streams[id] = newLiveLogStreamer()
	}

	for _, id := range fail {
		failing[id] = true
	}

	srv := newLogTestServer(t, c, &stackLogStreamer{streams: streams, fail: failing})

	return srv, streams
}

func TestGetLogsStackWaitReturnsTheFirstServiceToMatch(t *testing.T) {
	srv, streams := newStackWaitServer(t)
	stamp := stampAt(time.Now().Add(time.Second))

	go streams["svcb"].write(t, stamp+" ready\n")

	resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"stack": "demo",
		"wait":  float64(30),
	})
	if err != nil {
		t.Fatalf("get_logs: %v", err)
	}

	if len(resp.Lines) != 1 || resp.Lines[0].Attrs["serviceName"] != "demo_svcb" {
		t.Fatalf("lines = %+v, want the one line from demo_svcb", resp.Lines)
	}

	positions, ok := decodeScopedCursor(resp.Cursor)
	if !ok || positions["svcb"] != stamp {
		t.Errorf("cursor positions = %v, want svcb at %s", positions, stamp)
	}
}

func TestGetLogsStackWaitResumesPerService(t *testing.T) {
	srv, streams := newStackWaitServer(t)
	now := time.Now()
	cursor := encodeScopedCursor(map[string]string{
		"svca": stampAt(now.Add(-10 * time.Second)),
		"svcb": stampAt(now.Add(-2 * time.Second)),
	})

	go streams["svca"].write(t, stampAt(now.Add(-5*time.Second))+" late\n")

	resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"stack": "demo",
		"since": cursor,
		"wait":  float64(30),
	})
	if err != nil {
		t.Fatalf("get_logs: %v", err)
	}

	if len(resp.Lines) != 1 || resp.Lines[0].Message != "late" {
		t.Fatalf("lines = %+v, want svca's line past its own position", resp.Lines)
	}
}

func TestGetLogsStackWaitTimesOutKeepingTheCursor(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		srv, _ := newStackWaitServer(t)
		started := time.Now()

		resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
			"stack": "demo",
			"wait":  float64(1),
		})
		if err != nil {
			t.Fatalf("get_logs: %v", err)
		}

		if !resp.TimedOut {
			t.Fatal("timedOut = false, want true")
		}

		cursor, err := time.Parse(time.RFC3339Nano, resp.Cursor)
		if err != nil || cursor.Sub(started).Abs() > time.Second {
			t.Errorf("cursor = %q, want the moment of the call", resp.Cursor)
		}
	})

	t.Run("scoped", func(t *testing.T) {
		srv, _ := newStackWaitServer(t)
		since := encodeScopedCursor(map[string]string{
			"svca": stampAt(time.Now().Add(-time.Minute)),
		})

		resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
			"stack": "demo",
			"since": since,
			"wait":  float64(1),
		})
		if err != nil {
			t.Fatalf("get_logs: %v", err)
		}

		if !resp.TimedOut || resp.Cursor != since {
			t.Errorf("timedOut = %v, cursor = %q; want true, %q", resp.TimedOut, resp.Cursor, since)
		}
	})
}

func TestGetLogsStackWaitReportsAFailedService(t *testing.T) {
	srv, streams := newStackWaitServer(t, "svca")

	go streams["svcb"].write(t, stampAt(time.Now().Add(time.Second))+" ready\n")

	resp, err := callGetLogs(t, context.Background(), srv, map[string]any{
		"stack": "demo",
		"wait":  float64(30),
	})
	if err != nil {
		t.Fatalf("get_logs: %v", err)
	}

	if len(resp.Lines) != 1 {
		t.Fatalf("lines = %d, want 1", len(resp.Lines))
	}

	if len(resp.Errors) != 1 || !strings.Contains(resp.Errors[0], "demo_svca") {
		t.Errorf("errors = %v, want demo_svca named", resp.Errors)
	}
}
