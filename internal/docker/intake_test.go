package docker

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/docker/docker/api/types/events"
)

func TestBoundedIntake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		input := make(chan events.Message)
		q := make(chan queuedEvent, 2)
		done := make(chan error, 1)
		go func() { done <- receiveEvents(ctx, cancel, input, nil, q) }()
		input <- events.Message{}
		input <- events.Message{}
		synctest.Wait()
		time.Sleep(time.Second)
		if len(q) != 2 || ctx.Err() != nil {
			t.Fatal("blocked consumer stalled reader")
		}
		input <- events.Message{}
		if !errors.Is(<-done, errOverflow) || !errors.Is(context.Cause(ctx), errOverflow) {
			t.Fatal("overflow did not interrupt the generation")
		}
		if time.Since((<-q).received) != time.Second {
			t.Fatal("queue delay lost")
		}
	})
}
