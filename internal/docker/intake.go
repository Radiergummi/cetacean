package docker

import (
	"context"
	"errors"
	"time"

	"github.com/docker/docker/api/types/events"
)

const eventBufferSize = 1024

var errOverflow = errors.New("event backlog exceeded capacity, resync required")

type queuedEvent struct {
	message  events.Message
	received time.Time
}

// Only the watcher mutates state. The reader can keep draining Docker during
// disk writes and slow inspects. Overflow invalidates this generation and
// cancels in-flight Docker reads before Run takes a replacement snapshot.
func receiveEvents(
	ctx context.Context,
	cancel context.CancelCauseFunc,
	messages <-chan events.Message,
	failures <-chan error,
	queue chan<- queuedEvent,
) error {
	defer close(queue)
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case err := <-failures:
			return err
		case msg, ok := <-messages:
			if !ok {
				return nil
			}
			select {
			case queue <- queuedEvent{msg, time.Now()}:
			default:
				cancel(errOverflow)
				return errOverflow
			}
		}
	}
}
