package mcp

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/docker/docker/api/types/swarm"
	mcplib "github.com/mark3labs/mcp-go/mcp"

	"github.com/radiergummi/cetacean/internal/docker"
	"github.com/radiergummi/cetacean/internal/logs"
)

const (
	maxLogWait = 5 * time.Minute

	// logWaitGrace is how long a wait keeps collecting after its first match,
	// so a burst of lines comes back as one answer rather than one per call.
	logWaitGrace = time.Second

	// maxConcurrentLogWaits bounds the waits holding Docker follow streams
	// open. Only a wait's first read takes a log-read slot, so waiting agents
	// cannot starve reads.
	maxConcurrentLogWaits = 16
)

// logWait resolves how long a get_logs call may block, rounded up to whole
// seconds; zero means not at all.
func logWait(req mcplib.CallToolRequest) time.Duration {
	seconds := math.Ceil(req.GetFloat("wait", 0))
	if !(seconds > 0) {
		return 0
	}

	return time.Duration(min(seconds, maxLogWait.Seconds())) * time.Second
}

// resolveWaitSince pins a wait's start to a canonical timestamp. A relative or
// absent `since` would otherwise come back as the cursor of a timed-out wait
// and move on every call that resumes from it.
func resolveWaitSince(since string, now time.Time) (string, error) {
	if since == "" {
		since = now.UTC().Format(time.RFC3339Nano)
	}

	if strings.HasPrefix(since, scopedCursorPrefix) {
		return since, nil
	}

	cursor, ok := logs.ParseCursor(since)
	if !ok {
		return "", fmt.Errorf("since: %q is neither an RFC 3339 timestamp nor a duration", since)
	}

	return cursor, nil
}

func (s *Server) claimLogWait() (release func(), ok bool) {
	return claimSlot(s.logWaits)
}

// followTarget is one log stream a wait follows. service is set on a scoped
// wait, so each line says which service it came from.
type followTarget struct {
	kind    docker.LogKind
	id      string
	service *swarm.Service
}

func (t followTarget) name() string {
	if t.service != nil {
		return t.service.Spec.Name
	}

	return t.id
}

// waitLogs answers from the log as it stands when anything there matches, and
// otherwise follows it until a line does or the wait runs out.
func (s *Server) waitLogs(
	ctx context.Context,
	kind docker.LogKind,
	target string,
	opts logOptions,
	deadline time.Time,
) (LogResourceResponse, error) {
	release, err := s.claimLogRead(ctx)
	if err != nil {
		return LogResourceResponse{}, err
	}

	if s.logs == nil {
		defer release()

		return s.readLogsImpl(ctx, kind, target, opts)
	}

	follow := s.openFollow(ctx, []followTarget{{kind: kind, id: target}}, opts)
	defer follow.stop()

	first, err := s.readLogsImpl(ctx, kind, target, opts)
	release()

	if err != nil || len(first.Lines) > 0 {
		return first, err
	}

	if len(follow.failures) > 0 {
		return LogResourceResponse{}, fmt.Errorf("follow logs: %s", follow.failures[0])
	}

	matched, ended, err := follow.collect(ctx, deadline)
	if err != nil {
		return LogResourceResponse{}, err
	}

	resp := finishLogRead(matched, boundLogTail(opts.tail), opts.since)
	markWaitOutcome(&resp, first, ended, len(matched))

	return resp, nil
}

// markWaitOutcome keeps the first read's caveats, which bound what the wait
// followed too, discloses a cut of what it collected, which the cursor moves
// past for good, and says why a wait that matched nothing returned.
func markWaitOutcome(
	resp *LogResourceResponse,
	first LogResourceResponse,
	ended bool,
	collected int,
) {
	resp.Truncated = resp.Truncated || first.Truncated
	notes := []string{}

	if first.Note != "" {
		notes = append(notes, first.Note)
	}

	if collected > len(resp.Lines) {
		resp.Truncated = true
		notes = append(notes, fmt.Sprintf(
			"%d matching lines arrived and were cut to the newest %d; the "+
				"cursor moves past the rest — raise `tail` to keep them",
			collected, len(resp.Lines),
		))
	}

	switch {
	case len(resp.Lines) > 0:
	case ended:
		notes = append(notes, "the log stream ended before a matching line arrived: "+
			"a task's stream ends when the task exits")
	default:
		resp.TimedOut = true
	}

	resp.Note = strings.Join(notes, "; ")
}

// liveFollow is the follow streams of one wait. They are opened before the
// wait's first read and carry live lines only, so a line written between the
// two is in one of them, and no live line is judged by its node's clock.
type liveFollow struct {
	arrivals chan logs.LogLine
	finished chan struct{}
	open     int
	failures []string
	stop     context.CancelFunc
}

func (s *Server) openFollow(
	ctx context.Context,
	targets []followTarget,
	opts logOptions,
) *liveFollow {
	followCtx, cancel := context.WithCancel(ctx)
	follow := &liveFollow{
		arrivals: make(chan logs.LogLine),
		finished: make(chan struct{}, len(targets)),
		stop:     cancel,
	}

	for _, target := range targets {
		reader, err := s.logs.Logs(followCtx, target.kind, target.id, "0", true, "", "")
		if err != nil {
			follow.failures = append(follow.failures, fmt.Sprintf("%s: %v", target.name(), err))

			continue
		}

		follow.open++

		go func() {
			<-followCtx.Done()
			_ = reader.Close()
		}()

		parsed := make(chan logs.LogLine)

		go func() {
			_ = logs.StreamDockerLogs(reader, parsed)
			close(parsed)
		}()

		go forwardFollowed(followCtx, target, opts, parsed, follow.arrivals, follow.finished)
	}

	return follow
}

// collect returns the lines that pass the filters, logWaitGrace after the
// first of them. It returns early when every stream has ended, and with the
// context's error when the caller goes away.
func (f *liveFollow) collect(
	ctx context.Context,
	until time.Time,
) (matched []logs.LogLine, ended bool, err error) {
	if f.open == 0 {
		return nil, true, nil
	}

	deadline := time.NewTimer(time.Until(until))
	defer deadline.Stop()

	var grace <-chan time.Time

	for {
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()

		case <-deadline.C:
			return matched, false, nil

		case <-grace:
			return matched, false, nil

		case line := <-f.arrivals:
			matched = append(matched, line)
			if grace == nil {
				grace = time.After(logWaitGrace)
			}

		case <-f.finished:
			if f.open--; f.open == 0 {
				return matched, true, nil
			}
		}
	}
}

// forwardFollowed passes on the lines of one stream that pass the filters, and
// reports the stream's end. Once the wait is over it drains the stream without
// forwarding, so the parser feeding it is never left blocked on a send.
func forwardFollowed(
	ctx context.Context,
	target followTarget,
	opts logOptions,
	parsed <-chan logs.LogLine,
	arrivals chan<- logs.LogLine,
	finished chan<- struct{},
) {
	for line := range parsed {
		one := []logs.LogLine{line}
		if len(filterLogContains(filterLogLines(one, opts.level), opts.contains)) == 0 {
			continue
		}

		if target.service != nil {
			line.Attrs = maps.Clone(line.Attrs)
			if line.Attrs == nil {
				line.Attrs = map[string]string{}
			}

			line.Attrs["serviceName"] = target.service.Spec.Name
			line.Attrs["serviceId"] = target.service.ID
		}

		select {
		case arrivals <- line:
		case <-ctx.Done():
		}
	}

	if ctx.Err() == nil {
		finished <- struct{}{}
	}
}

// waitScopedLogs is waitLogs over every service in a stack, each resuming from
// its own position in a scoped cursor, under one deadline.
func (s *Server) waitScopedLogs(
	ctx context.Context,
	stack string,
	opts logOptions,
	deadline time.Time,
) (LogResourceResponse, error) {
	release, err := s.claimLogRead(ctx)
	if err != nil {
		return LogResourceResponse{}, err
	}

	if s.logs == nil {
		defer release()

		return s.readScopedLogs(ctx, "stack", stack, opts)
	}

	services, _, err := s.servicesInScope(ctx, "stack", stack)
	if err != nil {
		release()

		return LogResourceResponse{}, err
	}

	targets := make([]followTarget, 0, len(services))
	for i := range services {
		targets = append(targets, followTarget{
			kind:    docker.ServiceLog,
			id:      services[i].ID,
			service: &services[i],
		})
	}

	follow := s.openFollow(ctx, targets, opts)
	defer follow.stop()

	first, err := s.readScopedLogs(ctx, "stack", stack, opts)
	release()

	if err != nil || len(first.Lines) > 0 {
		return first, err
	}

	matched, ended, err := follow.collect(ctx, deadline)
	if err != nil {
		return LogResourceResponse{}, err
	}

	// The read's cursor holds a position for every service, the quiet ones at
	// a plain `since`; the follow's lines move only the services they came from.
	resumed, _ := decodeScopedCursor(first.Cursor)

	resp := finishLogRead(matched, boundLogTail(opts.tail), opts.since)
	resp.Errors = append([]string{}, follow.failures...)
	slices.Sort(resp.Errors)

	if len(resp.Lines) > 0 {
		resp.Cursor = nextScopedCursor(services, resumed, "", resp.Lines)
	}

	markWaitOutcome(&resp, first, ended, len(matched))

	return resp, nil
}
