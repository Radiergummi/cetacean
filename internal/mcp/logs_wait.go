package mcp

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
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
	// open. They take no log-read slot, so waiting agents cannot starve reads.
	maxConcurrentLogWaits = 16
)

// logWait resolves how long a get_logs call may block; zero means not at all.
func logWait(req mcplib.CallToolRequest) time.Duration {
	wait := time.Duration(req.GetInt("wait", 0)) * time.Second
	if wait <= 0 {
		return 0
	}

	return min(wait, maxLogWait)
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
	since   string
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
	wait time.Duration,
) (LogResourceResponse, error) {
	resp, err := s.readLogsImpl(ctx, kind, target, opts)
	if err != nil || len(resp.Lines) > 0 || s.logs == nil {
		return resp, err
	}

	// The follow's backlog covers whatever was written between the read above
	// and the stream opening; `since` drops the rest of it.
	tail := strconv.Itoa(min(boundLogTail(opts.tail)*10, maxLogTail))
	targets := []followTarget{{kind: kind, id: target, since: opts.since}}

	matched, failures, ended, err := s.followLogs(ctx, targets, tail, opts, wait)
	if err != nil {
		return LogResourceResponse{}, err
	}

	if len(failures) > 0 {
		return LogResourceResponse{}, fmt.Errorf("follow logs: %s", failures[0])
	}

	resp = finishLogRead(matched, boundLogTail(opts.tail), opts.since)
	markWaitOutcome(&resp, ended)

	return resp, nil
}

// markWaitOutcome says why a wait that matched nothing returned.
func markWaitOutcome(resp *LogResourceResponse, ended bool) {
	if len(resp.Lines) > 0 {
		return
	}

	if ended {
		resp.Note = "the log stream ended before a matching line arrived: " +
			"a task's stream ends when the task exits"

		return
	}

	resp.TimedOut = true
}

// followLogs follows every target at once and returns the lines that pass the
// filters, logWaitGrace after the first of them. It returns early when every
// stream has ended, and with the context's error when the caller goes away.
func (s *Server) followLogs(
	ctx context.Context,
	targets []followTarget,
	tail string,
	opts logOptions,
	wait time.Duration,
) (matched []logs.LogLine, failures []string, ended bool, err error) {
	followCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	arrivals := make(chan logs.LogLine)
	finished := make(chan struct{}, len(targets))
	open := 0

	for _, target := range targets {
		reader, openErr := s.logs.Logs(
			followCtx,
			target.kind,
			target.id,
			tail,
			true,
			target.since,
			"",
		)
		if openErr != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", target.name(), openErr))

			continue
		}

		open++

		go func() {
			<-followCtx.Done()
			_ = reader.Close()
		}()

		parsed := make(chan logs.LogLine)

		go func() {
			_ = logs.StreamDockerLogs(reader, parsed)
			close(parsed)
		}()

		go forwardFollowed(followCtx, target, opts, parsed, arrivals, finished)
	}

	if open == 0 {
		return nil, failures, true, nil
	}

	deadline := time.NewTimer(wait)
	defer deadline.Stop()

	var grace <-chan time.Time

	for {
		select {
		case <-ctx.Done():
			return nil, failures, false, ctx.Err()

		case <-deadline.C:
			return matched, failures, false, nil

		case <-grace:
			return matched, failures, false, nil

		case line := <-arrivals:
			matched = append(matched, line)
			if grace == nil {
				grace = time.After(logWaitGrace)
			}

		case <-finished:
			if open--; open == 0 {
				return matched, failures, true, nil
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
	cursor, bounded := logs.ParseCursor(target.since)

	for line := range parsed {
		if bounded && !logs.Newer(line.Timestamp, cursor) {
			continue
		}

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
	wait time.Duration,
) (LogResourceResponse, error) {
	resp, err := s.readScopedLogs(ctx, "stack", stack, opts)
	if err != nil || len(resp.Lines) > 0 || s.logs == nil {
		return resp, err
	}

	services, _, err := s.servicesInScope(ctx, "stack", stack)
	if err != nil {
		return LogResourceResponse{}, err
	}

	resumed, perService := decodeScopedCursor(opts.since)
	targets := make([]followTarget, 0, len(services))

	for i := range services {
		since := opts.since
		if perService {
			since = resumed[services[i].ID]
		}

		targets = append(targets, followTarget{
			kind:    docker.ServiceLog,
			id:      services[i].ID,
			since:   since,
			service: &services[i],
		})
	}

	tail := strconv.Itoa(scopedTailPerService)

	matched, failures, ended, err := s.followLogs(ctx, targets, tail, opts, wait)
	if err != nil {
		return LogResourceResponse{}, err
	}

	resp = finishLogRead(matched, boundLogTail(opts.tail), opts.since)
	resp.Errors = append([]string{}, failures...)
	slices.Sort(resp.Errors)

	// A plain `since` leaves no position to keep when nothing arrived, and an
	// empty cursor would send the next call back to "now", past what it missed.
	if cursor := nextScopedCursor(services, resumed, resp.Lines); cursor != "" {
		resp.Cursor = cursor
	}

	markWaitOutcome(&resp, ended)

	return resp, nil
}
