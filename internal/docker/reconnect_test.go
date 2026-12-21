package docker

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/radiergummi/cetacean/internal/cache"
)

func TestReconnectRate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMockClient()
		close(m.errCh)
		w := NewWatcher(m, cache.New(nil), "")
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		w.Run(ctx)
		if got := m.fullSyncs.Load(); got != 4 {
			t.Fatalf("got %d sweeps in ten seconds", got)
		}
	})
	for _, tc := range []struct{ age, next time.Duration }{{0, maxBackoff}, {time.Minute, 2 * time.Second}} {
		delay, next := reconnectDelay(maxBackoff, tc.age)
		if next != tc.next || delay > maxBackoff || delay < 800*time.Millisecond {
			t.Fatal(delay, next)
		}
	}
}
