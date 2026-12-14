package mcp

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/swarm"

	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/config"
	"github.com/radiergummi/cetacean/internal/core"
	"github.com/radiergummi/cetacean/internal/docker"
	"github.com/radiergummi/cetacean/internal/logs"
)

// buildLogFrame mirrors the Docker multiplexed log frame format used by
// logs.ParseDockerLogs: [stream(1)][padding(3)][size(4 BE)][payload].
func buildLogFrame(stream byte, payload string) []byte {
	var buf bytes.Buffer
	buf.WriteByte(stream)
	buf.Write([]byte{0, 0, 0})
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(payload)))
	buf.WriteString(payload)
	return buf.Bytes()
}

type fakeLogStreamer struct {
	frames []byte
	err    error

	// mu guards the captured args below. A scoped read fans out over several
	// services at once, so one streamer is written from several goroutines;
	// the reads all happen after the fan-out has been waited on.
	mu sync.Mutex
	// captured call args
	calledKind  docker.LogKind
	calledID    string
	calledTail  string
	calledSince string
}

func (f *fakeLogStreamer) Logs(
	_ context.Context,
	kind docker.LogKind,
	id, tail string,
	_ bool,
	since, _ string,
) (io.ReadCloser, error) {
	f.mu.Lock()
	f.calledKind = kind
	f.calledID = id
	f.calledTail = tail
	f.calledSince = since
	err := f.err
	f.mu.Unlock()

	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(f.frames)), nil
}

func newLogTestServer(t *testing.T, c *cache.Cache, logs LogStreamer) *Server {
	t.Helper()
	cfg := config.DefaultMCPConfig()
	cfg.Enabled = true
	srv, err := New(core.New(c, nil), Options{
		Config:         cfg,
		GlobalOpsLevel: config.OpsReadOnly,
		Logs:           logs,
		AuthMode:       "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return srv
}

func TestReadServiceLogsReturnsParsedLines(t *testing.T) {
	c := cache.New(nil)
	streamer := &fakeLogStreamer{
		frames: append(
			buildLogFrame(1, "2024-01-01T00:00:00.000000000Z line 1\n"),
			buildLogFrame(2, "2024-01-01T00:00:01.000000000Z line 2\n")...,
		),
	}
	srv := newLogTestServer(t, c, streamer)

	got, err := srv.readServiceLogs(context.Background(), "svc1")
	if err != nil {
		t.Fatalf("readServiceLogs: %v", err)
	}
	resp, ok := got.(LogResourceResponse)
	if !ok {
		t.Fatalf("readServiceLogs returned %T, want LogResourceResponse", got)
	}
	if len(resp.Lines) != 2 {
		t.Fatalf("lines = %d, want 2", len(resp.Lines))
	}
	if resp.Cursor == "" {
		t.Error("cursor should be populated when lines present")
	}
	if streamer.calledID != "svc1" {
		t.Errorf("streamer called with id=%q, want svc1", streamer.calledID)
	}
}

// pausingLogStreamer sends one frame, pauses, then sends another: a remote
// node's lines arrive later than the local ones.
type pausingLogStreamer struct{ pause time.Duration }

func (f *pausingLogStreamer) Logs(
	ctx context.Context,
	_ docker.LogKind,
	_, _ string,
	_ bool,
	_, _ string,
) (io.ReadCloser, error) {
	reader, writer := io.Pipe()
	go func() {
		_, _ = writer.Write(buildLogFrame(1, "2024-01-01T00:00:00.000000000Z local\n"))
		select {
		case <-ctx.Done():
			_ = writer.CloseWithError(ctx.Err())
			return
		case <-time.After(f.pause):
		}
		_, _ = writer.Write(buildLogFrame(1, "2024-01-01T00:00:01.000000000Z remote\n"))
		_ = writer.Close()
	}()

	return reader, nil
}

// A read waits as long after the last line as the REST log endpoint does, so
// a slower node's lines are not dropped.
func TestReadServiceLogsWaitsForSlowerStreams(t *testing.T) {
	srv := newLogTestServer(t, cache.New(nil), &pausingLogStreamer{pause: time.Second})

	got, err := srv.readServiceLogs(context.Background(), "svc1")
	if err != nil {
		t.Fatalf("readServiceLogs: %v", err)
	}
	if resp := got.(LogResourceResponse); len(resp.Lines) != 2 {
		t.Errorf("lines = %d, want 2: a line after a pause was dropped", len(resp.Lines))
	}
}

func TestReadServiceLogsWithoutStreamerReturnsEmpty(t *testing.T) {
	c := cache.New(nil)
	srv := newLogTestServer(t, c, nil)

	got, err := srv.readServiceLogs(context.Background(), "svc1")
	if err != nil {
		t.Fatalf("readServiceLogs: %v", err)
	}
	resp, ok := got.(LogResourceResponse)
	if !ok {
		t.Fatalf("returned %T, want LogResourceResponse", got)
	}
	if len(resp.Lines) != 0 {
		t.Errorf("expected zero lines, got %d", len(resp.Lines))
	}
}

func TestReadServiceLogsPropagatesStreamerError(t *testing.T) {
	c := cache.New(nil)
	streamer := &fakeLogStreamer{err: errors.New("docker unavailable")}
	srv := newLogTestServer(t, c, streamer)

	_, err := srv.readServiceLogs(context.Background(), "svc1")
	if err == nil || !strings.Contains(err.Error(), "docker unavailable") {
		t.Fatalf("expected docker-unavailable error, got %v", err)
	}
}

// The cursor is the newest returned timestamp verbatim, at fixed nanosecond
// width: RFC3339Nano trims trailing zeros, so a cursor from a line at
// .999999999Z would come back as a bare second and sort above the whole of it.
// Filtering excludes the boundary line, so no advance is needed.
func TestReadServiceLogsCursorKeepsFullPrecision(t *testing.T) {
	c := cache.New(nil)
	streamer := &fakeLogStreamer{
		frames: buildLogFrame(1, "2024-01-01T00:00:57.999999999Z last\n"),
	}
	srv := newLogTestServer(t, c, streamer)

	got, err := srv.readLogsImpl(context.Background(), docker.ServiceLog, "svc1", logOptions{})
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if got.Cursor != "2024-01-01T00:00:57.999999999Z" {
		t.Errorf("cursor = %q, want the newest timestamp at full precision", got.Cursor)
	}
}

// Docker interleaves the output of a service's tasks, so the last line to
// arrive is not necessarily the newest. Taking its timestamp as the cursor
// moved the cursor backwards and dropped everything in between on the next
// read.
func TestReadServiceLogsCursorIsTheNewestNotTheLastToArrive(t *testing.T) {
	c := cache.New(nil)
	streamer := &fakeLogStreamer{
		frames: append(
			buildLogFrame(1, "2024-01-01T00:00:05.000000000Z from task a\n"),
			buildLogFrame(1, "2024-01-01T00:00:03.000000000Z from task b\n")...,
		),
	}
	srv := newLogTestServer(t, c, streamer)

	got, err := srv.readLogsImpl(context.Background(), docker.ServiceLog, "svc1", logOptions{})
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if got.Cursor != "2024-01-01T00:00:05.000000000Z" {
		t.Errorf("cursor = %q, want the newest timestamp seen", got.Cursor)
	}
	if got.Lines[0].Message != "from task b" {
		t.Errorf("lines = %+v, want them sorted oldest first", got.Lines)
	}
}

// The widened fetch a cursored read needs is an implementation detail: the
// caller asked for `tail` lines and the schema documents that as the number
// returned.
func TestReadServiceLogsTruncatesToRequestedTail(t *testing.T) {
	c := cache.New(nil)

	var frames []byte
	for i := range 30 {
		frames = append(
			frames,
			buildLogFrame(1, fmt.Sprintf("2024-01-01T00:00:%02d.000000000Z line\n", i))...,
		)
	}

	srv := newLogTestServer(t, c, &fakeLogStreamer{frames: frames})

	got, err := srv.readLogsImpl(context.Background(), docker.ServiceLog, "svc1", logOptions{
		tail:  5,
		since: "2024-01-01T00:00:00.000000000Z",
	})
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if len(got.Lines) != 5 {
		t.Errorf("got %d lines, want at most the requested tail of 5", len(got.Lines))
	}
}

func TestFilterLogLinesByLevel(t *testing.T) {
	lines := []logs.LogLine{
		{Message: "DEBUG something happened"},
		{Message: "INFO request handled"},
		{Message: "WARN slow response"},
		{Message: "ERROR boom"},
		{Message: "FATAL crashed"},
	}
	got := filterLogLines(lines, "warn")
	if len(got) != 3 {
		t.Errorf("warn filter kept %d lines, want 3", len(got))
	}
	got = filterLogLines(lines, "fatal")
	if len(got) != 1 || !strings.Contains(got[0].Message, "FATAL") {
		t.Errorf("fatal filter = %v, want only the FATAL line", got)
	}
	got = filterLogLines(lines, "")
	if len(got) != len(lines) {
		t.Errorf("empty filter dropped lines: kept %d of %d", len(got), len(lines))
	}
}

func TestGetLogsToolReturnsJSONResponse(t *testing.T) {
	c := cache.New(nil)
	streamer := &fakeLogStreamer{
		frames: buildLogFrame(1, "2024-01-01T00:00:00.000000000Z hello\n"),
	}
	srv := newLogTestServer(t, c, streamer)

	td, ok := srv.findTool("get_logs")
	if !ok {
		t.Fatal("get_logs not registered")
	}
	out, err := td.handler(context.Background(), newCallToolRequest("get_logs", map[string]any{
		"service": "svc1",
		"tail":    float64(50),
	}))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	var resp LogResourceResponse
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("unmarshal: %v: %s", err, out)
	}
	if len(resp.Lines) != 1 {
		t.Errorf("lines = %d, want 1", len(resp.Lines))
	}
	if streamer.calledTail != "50" {
		t.Errorf("streamer tail = %q, want 50", streamer.calledTail)
	}
}

func TestGetLogsToolRequiresService(t *testing.T) {
	c := cache.New(nil)
	srv := newLogTestServer(t, c, &fakeLogStreamer{})
	td, _ := srv.findTool("get_logs")

	_, err := td.handler(context.Background(), newCallToolRequest("get_logs", map[string]any{}))
	if err == nil {
		t.Fatal("expected error when service arg missing")
	}
}

// The get_logs cursor is only meaningful if passing it back returns newer
// lines. Docker ignores Since for service logs, so the filter has to happen
// here — without it every call returns the same newest lines and an agent
// paging through a log loops on the same output.
func TestReadServiceLogsHonoursCursor(t *testing.T) {
	c := cache.New(nil)
	streamer := &fakeLogStreamer{
		frames: append(
			append(
				buildLogFrame(1, "2024-01-01T00:00:00.000000000Z before\n"),
				buildLogFrame(1, "2024-01-01T00:00:01.000000000Z at cursor\n")...,
			),
			buildLogFrame(1, "2024-01-01T00:00:02.000000000Z after\n")...,
		),
	}
	srv := newLogTestServer(t, c, streamer)

	got, err := srv.readLogsImpl(
		context.Background(),
		docker.ServiceLog,
		"svc1",
		logOptions{since: "2024-01-01T00:00:01.000000000Z"},
	)
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if len(got.Lines) != 1 {
		t.Fatalf("got %d lines, want only the one after the cursor: %+v", len(got.Lines), got.Lines)
	}
	if !strings.Contains(got.Lines[0].Message, "after") {
		t.Errorf("line = %q, want the line after the cursor", got.Lines[0].Message)
	}
}

// nextCursor must skip untimestamped lines when picking what to advance:
// parseLine leaves Timestamp empty for a line of unexpected shape, and an empty
// cursor means the client's next call sends no `since` and paging loops on the
// newest lines again.
func TestReadServiceLogsCursorSkipsUntimestampedTrailingLine(t *testing.T) {
	c := cache.New(nil)
	streamer := &fakeLogStreamer{
		frames: append(
			buildLogFrame(1, "2024-01-01T00:00:00.000000000Z first\n"),
			buildLogFrame(1, "no timestamp last\n")...,
		),
	}
	srv := newLogTestServer(t, c, streamer)

	got, err := srv.readLogsImpl(context.Background(), docker.ServiceLog, "svc1", logOptions{})
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if len(got.Lines) != 2 {
		t.Fatalf("got %d lines, want both returned: %+v", len(got.Lines), got.Lines)
	}

	want := "2024-01-01T00:00:00.000000000Z"
	if got.Cursor != want {
		t.Errorf("cursor = %q, want %q (taken from the last timestamped line)", got.Cursor, want)
	}
}

// When no returned line carries a timestamp at all, the cursor must fall
// back to the one the caller passed in rather than going empty — an empty
// cursor tells the client to start over at the newest lines, losing its
// place.
func TestReadServiceLogsCursorFallsBackToIncomingSinceWhenNoneTimestamped(t *testing.T) {
	c := cache.New(nil)
	streamer := &fakeLogStreamer{
		frames: buildLogFrame(1, "no timestamp only\n"),
	}
	srv := newLogTestServer(t, c, streamer)

	got, err := srv.readLogsImpl(
		context.Background(),
		docker.ServiceLog,
		"svc1",
		logOptions{since: "2024-01-01T00:00:00.000000000Z"},
	)
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if len(got.Lines) != 1 {
		t.Fatalf("got %d lines, want 1: %+v", len(got.Lines), got.Lines)
	}
	if got.Cursor != "2024-01-01T00:00:00.000000000Z" {
		t.Errorf("cursor = %q, want the incoming since unchanged", got.Cursor)
	}
}

// A pathological tail must never reach Docker. The since-widening multiply
// used to run before the clamp, so a huge tail overflowed to a negative
// number that slipped past both min() and the upper bound — and moby reads a
// negative tail as "every line ever logged".
func TestReadServiceLogsClampsPathologicalTail(t *testing.T) {
	c := cache.New(nil)
	streamer := &fakeLogStreamer{
		frames: buildLogFrame(1, "2024-01-01T00:00:02.000000000Z line\n"),
	}
	srv := newLogTestServer(t, c, streamer)

	_, err := srv.readLogsImpl(context.Background(), docker.ServiceLog, "svc1", logOptions{
		tail:  math.MaxInt,
		since: "2024-01-01T00:00:01.000000000Z",
	})
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	tail, err := strconv.Atoi(streamer.calledTail)
	if err != nil {
		t.Fatalf("streamer tail %q is not a number: %v", streamer.calledTail, err)
	}
	if tail <= 0 || tail > maxLogTail {
		t.Errorf("streamer tail = %d, want a positive value no larger than %d", tail, maxLogTail)
	}
}

// A cursor the server cannot compare is worse than no cursor: every line
// filters out, the response echoes the same unusable value back, and the
// client pages forever on an empty result. Reject it up front instead.
func TestReadServiceLogsRejectsUnparseableSince(t *testing.T) {
	c := cache.New(nil)
	srv := newLogTestServer(t, c, &fakeLogStreamer{})

	_, err := srv.readLogsImpl(
		context.Background(),
		docker.ServiceLog,
		"svc1",
		logOptions{since: "5m"},
	)
	if err == nil {
		t.Fatal("expected an error for a since value that is not an RFC 3339 timestamp")
	}
	if !strings.Contains(err.Error(), "since") {
		t.Errorf("error = %q, want it to name the offending argument", err)
	}
}

// TestGetLogsPointsAtTheLogWidget is the tool half of the MCP Apps contract: a
// host learns which view renders a result from the tool's _meta, so a tool that
// does not name its widget renders as a wall of JSON instead.
func TestGetLogsPointsAtTheLogWidget(t *testing.T) {
	srv := newToolTestServer(t, cache.New(nil), &fakeWriteClient{}, config.OpsReadOnly)

	td, ok := srv.findTool("get_logs")
	if !ok {
		t.Fatal("get_logs is not registered at OpsReadOnly")
	}

	if td.widget != "logs" {
		t.Errorf("widget = %q, want logs", td.widget)
	}

	if td.tool.Meta == nil {
		t.Fatal("get_logs carries no _meta; hosts cannot find its widget")
	}

	uri := uiResourceURI("logs")
	if got := td.tool.Meta.AdditionalFields[uiResourceURIMetaKey]; got != uri {
		t.Errorf("_meta[%q] = %v, want %q", uiResourceURIMetaKey, got, uri)
	}
}

// The output of a replica that has already died is what an operator needs after
// a crash, and Swarm keeps it only until the task record leaves the history
// window. Reading the parent service does not substitute: its log stream drops
// a task's lines once the task is gone.
func TestGetLogsToolReadsATaskDirectly(t *testing.T) {
	c := cache.New(nil)
	c.SetService(swarm.Service{
		ID:   "svc1",
		Spec: swarm.ServiceSpec{Annotations: swarm.Annotations{Name: "flaky"}},
	})
	c.SetTask(swarm.Task{ID: "task1", ServiceID: "svc1"})

	streamer := &fakeLogStreamer{
		frames: buildLogFrame(1, "2024-01-01T00:00:00.000000000Z fatal: connection refused\n"),
	}
	srv := newLogTestServer(t, c, streamer)

	td, ok := srv.findTool("get_logs")
	if !ok {
		t.Fatal("get_logs not registered")
	}

	out, err := td.handler(context.Background(), newCallToolRequest("get_logs", map[string]any{
		"task": "task1",
	}))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	if streamer.calledKind != docker.TaskLog {
		t.Errorf("streamer kind = %v, want docker.TaskLog", streamer.calledKind)
	}

	if streamer.calledID != "task1" {
		t.Errorf("streamer id = %q, want the task's own id", streamer.calledID)
	}

	var resp LogResourceResponse
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("unmarshal: %v: %s", err, out)
	}

	if len(resp.Lines) != 1 {
		t.Fatalf("lines = %d, want the dead task's final line", len(resp.Lines))
	}
}

// TestGetLogsToolRejectsBothTargets — service and task name different streams,
// and silently preferring one would hand back logs the caller did not ask for.
func TestGetLogsToolRejectsBothTargets(t *testing.T) {
	c := cache.New(nil)
	srv := newLogTestServer(t, c, &fakeLogStreamer{})
	td, _ := srv.findTool("get_logs")

	_, err := td.handler(context.Background(), newCallToolRequest("get_logs", map[string]any{
		"service": "svc1",
		"task":    "task1",
	}))
	if err == nil {
		t.Fatal("expected an error when both service and task are given")
	}
}

// `contains` narrows after the fetch, because Docker knows nothing about it.
// Fetching only `tail` lines and grepping those returns the matches among the
// newest N lines rather than the newest N matches — so on a scoped read, where
// the per-service tail is 50, an error sixty lines back is simply invisible.
func TestGetLogsWidensTheFetchForAServerSideFilter(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts logOptions
		want string
	}{
		{"plain", logOptions{tail: 50}, "50"},
		{"contains", logOptions{tail: 50, contains: "OutOfMemory"}, "500"},
		{"level", logOptions{tail: 50, level: "error"}, "500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			streamer := &fakeLogStreamer{
				frames: buildLogFrame(1, "2024-01-01T00:00:00.000000000Z OutOfMemory error\n"),
			}
			srv := newLogTestServer(t, cache.New(nil), streamer)

			if _, err := srv.readLogsImpl(
				context.Background(), docker.ServiceLog, "svc1", tc.opts,
			); err != nil {
				t.Fatalf("readLogsImpl: %v", err)
			}

			if streamer.calledTail != tc.want {
				t.Errorf("streamer tail = %q, want %q", streamer.calledTail, tc.want)
			}
		})
	}
}

// The wide scopes must be rejected against the narrow ones exactly as service
// and task are against each other. Returning from the first match would resolve
// a conflict by the order the checks happen to be written in, so a call naming
// `service` and `cluster` would silently read the whole cluster.
func TestGetLogsToolRejectsConflictingScopes(t *testing.T) {
	c := cache.New(nil)
	srv := newLogTestServer(t, c, &fakeLogStreamer{})
	td, _ := srv.findTool("get_logs")

	conflicts := []map[string]any{
		{"service": "svc1", "cluster": true},
		{"service": "svc1", "stack": "demo"},
		{"task": "task1", "cluster": true},
		{"stack": "demo", "cluster": true},
	}

	for _, args := range conflicts {
		_, err := td.handler(context.Background(), newCallToolRequest("get_logs", args))
		if err == nil {
			t.Errorf("%v: expected an error; a call may name exactly one scope", args)

			continue
		}

		if !strings.Contains(err.Error(), "mutually exclusive") {
			t.Errorf("%v: error = %q, want it to say the scopes are mutually exclusive", args, err)
		}
	}
}

// Naming no scope at all is still an error, and the message must name every
// scope rather than only the two it used to offer.
func TestGetLogsToolRequiresAScope(t *testing.T) {
	c := cache.New(nil)
	srv := newLogTestServer(t, c, &fakeLogStreamer{})
	td, _ := srv.findTool("get_logs")

	_, err := td.handler(context.Background(), newCallToolRequest("get_logs", map[string]any{}))
	if err == nil {
		t.Fatal("expected an error when no scope is given")
	}

	for _, scope := range []string{"service", "task", "stack", "cluster"} {
		if !strings.Contains(err.Error(), scope) {
			t.Errorf("error = %q, want it to name %q", err, scope)
		}
	}
}

// Docker ignores `since` for service logs, so the window is enforced by
// filtering after a fetch that `tail` bounds. A service chatty enough to fill
// that bound answers with a fraction of the window asked for: "nothing happened
// in the last hour" and "here are the newest 100 lines" are not the same answer.
func TestReadLogsReportsAWindowTheTailCeilingCutShort(t *testing.T) {
	// One line past the ceiling the widened fetch uses, all newer than the
	// `since` below, so filtering removes nothing and only the ceiling binds.
	var frames []byte
	for i := range maxLogTail {
		frames = append(frames, buildLogFrame(1, fmt.Sprintf(
			"2026-09-06T14:03:%02d.%06dZ line %d\n", i%60, i, i,
		))...)
	}

	streamer := &fakeLogStreamer{frames: frames}
	srv := newLogTestServer(t, cache.New(nil), streamer)

	resp, err := srv.readLogsImpl(
		context.Background(), docker.ServiceLog, "svc",
		logOptions{tail: 10, since: "2026-09-06T13:58:00Z"},
	)
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if !resp.Truncated {
		t.Error("the read hit its line ceiling before the requested window and did not say so")
	}

	if resp.Oldest == "" {
		t.Error("Oldest must report how far back the answer actually reaches")
	}

	if resp.Note == "" {
		t.Error("a shortened window needs a note; the model reasons over the payload")
	}
}

// The common case must stay quiet. A read that reached the start of its window
// has nothing to caveat, and a note on every call trains the reader to skip it.
func TestReadLogsDoesNotClaimTruncationWhenTheWindowWasCovered(t *testing.T) {
	frames := append(
		buildLogFrame(1, "2026-09-06T14:03:01.000000Z first\n"),
		buildLogFrame(1, "2026-09-06T14:03:02.000000Z second\n")...,
	)

	streamer := &fakeLogStreamer{frames: frames}
	srv := newLogTestServer(t, cache.New(nil), streamer)

	resp, err := srv.readLogsImpl(
		context.Background(), docker.ServiceLog, "svc",
		logOptions{tail: 100, since: "2026-09-06T13:58:00Z"},
	)
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if resp.Truncated {
		t.Error("reported truncation on a read that covered its whole window")
	}

	if resp.Note != "" {
		t.Errorf("unexpected note on a complete read: %q", resp.Note)
	}

	if resp.Oldest != "2026-09-06T14:03:01.000000Z" {
		t.Errorf("Oldest = %q, want the earliest line returned", resp.Oldest)
	}
}

// taskLogFrames builds `count` lines attributed to `taskID`, the way Docker
// does when Details is on — which is how a read can tell one replica's stream
// from another's.
func taskLogFrames(taskID string, count int) []byte {
	var frames []byte
	for i := range count {
		frames = append(frames, buildLogFrame(1, fmt.Sprintf(
			"2026-09-06T14:%02d:%02d.%06dZ com.docker.swarm.task.id=%s line %d\n",
			i/60%60, i%60, i, taskID, i,
		))...)
	}

	return frames
}

// Docker applies `tail` to each of a service's task streams and interleaves the
// results, so a three-replica read holds up to three full windows. Comparing
// the merged total against the bound reports a complete answer as a partial
// one — the same lie the field exists to prevent, told backwards.
func TestReadLogsDoesNotCountReplicasAgainstThePerStreamCeiling(t *testing.T) {
	// Three streams, each well inside the widened ceiling, but well over it
	// once merged.
	var frames []byte
	for _, taskID := range []string{"t-1", "t-2", "t-3"} {
		frames = append(frames, taskLogFrames(taskID, 60)...)
	}

	streamer := &fakeLogStreamer{frames: frames}
	srv := newLogTestServer(t, cache.New(nil), streamer)

	resp, err := srv.readLogsImpl(
		context.Background(), docker.ServiceLog, "svc",
		// tail 10 widens the fetch to 100; no stream reached it, the merge did.
		logOptions{tail: 10, since: "2026-09-06T00:00:00Z"},
	)
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if resp.Truncated {
		t.Errorf(
			"reported truncation on a read where no stream hit its ceiling "+
				"(note %q)",
			resp.Note,
		)
	}
}

// A stream that really did fill its budget is still reported, replicas or not.
func TestReadLogsReportsAPerStreamCeilingAcrossReplicas(t *testing.T) {
	frames := append(taskLogFrames("t-quiet", 5), taskLogFrames("t-loud", 100)...)

	streamer := &fakeLogStreamer{frames: frames}
	srv := newLogTestServer(t, cache.New(nil), streamer)

	resp, err := srv.readLogsImpl(
		context.Background(), docker.ServiceLog, "svc",
		logOptions{tail: 10, since: "2026-09-06T00:00:00Z"},
	)
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if !resp.Truncated {
		t.Error("a stream filled the ceiling and the answer did not say so")
	}
}

// A full stream whose oldest line is already before `since` covered the window,
// however much history the service has. A wait always reads with `since`, so
// getting this wrong caveats every wait on a busy service.
func TestReadLogsDoesNotClaimTruncationWhenAFullStreamReachedSince(t *testing.T) {
	streamer := &fakeLogStreamer{frames: taskLogFrames("t-1", 100)}
	srv := newLogTestServer(t, cache.New(nil), streamer)

	resp, err := srv.readLogsImpl(
		context.Background(), docker.ServiceLog, "svc",
		logOptions{tail: 10, since: "2026-09-06T14:01:00Z"},
	)
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if resp.Truncated || resp.Note != "" {
		t.Errorf(
			"truncated = %v, note %q; the fetch reached back past since",
			resp.Truncated,
			resp.Note,
		)
	}
}

// `tail` is widened for `contains` and `level` exactly as for `since`, so a
// grep fills the ceiling too — and `since` is optional, which makes this the
// common shape. truncated: false on a search that matched nothing and never
// reached the older lines is the confusion the field exists to end.
func TestReadLogsReportsACeilingOnAGrepWithoutSince(t *testing.T) {
	streamer := &fakeLogStreamer{frames: taskLogFrames("t-1", 100)}
	srv := newLogTestServer(t, cache.New(nil), streamer)

	resp, err := srv.readLogsImpl(
		context.Background(), docker.ServiceLog, "svc",
		logOptions{tail: 10, contains: "no-such-string"},
	)
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if len(resp.Lines) != 0 {
		t.Fatalf("lines = %d, want none to match", len(resp.Lines))
	}

	if !resp.Truncated {
		t.Error(
			"a grep that matched nothing after filling its budget claimed to " +
				"have looked further",
		)
	}

	if resp.Note == "" {
		t.Error("the note is the half a model reads; an empty one discloses nothing")
	}
}

// A plain tail is not a truncation. The caller asked for N lines and got N;
// there is no window it fell short of, and a caveat on every full read trains
// the reader to skip the ones that matter.
func TestReadLogsDoesNotClaimTruncationOnAPlainTail(t *testing.T) {
	streamer := &fakeLogStreamer{frames: taskLogFrames("t-1", 10)}
	srv := newLogTestServer(t, cache.New(nil), streamer)

	resp, err := srv.readLogsImpl(
		context.Background(), docker.ServiceLog, "svc",
		logOptions{tail: 10},
	)
	if err != nil {
		t.Fatalf("readLogsImpl: %v", err)
	}

	if resp.Truncated {
		t.Errorf("reported truncation on an unfiltered tail (note %q)", resp.Note)
	}
}
