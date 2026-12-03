package audit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"
)

const (
	writeDeadline = 2 * time.Second
	queueLimit    = 1024
)

// File appends records to a file in the order they arrive and fails closed.
// Regular files take no deadlines, so one goroutine writes aside and a caller
// gives up at the deadline. An unsettled record still queued then is withdrawn;
// a settled one stays, and lands late behind a stuck write. Either way it failed.
type File struct {
	open     func() (io.WriteCloser, error)
	deadline time.Duration
	limit    int

	mu      sync.Mutex
	w       io.WriteCloser
	queue   []*queuedWrite
	dropped int
	drained chan struct{} // closed when the running drain ends; nil if none is

	busy chan struct{}
}

type queuedWrite struct {
	line    []byte
	settled bool
	done    chan error
}

func OpenFile(path string) (*File, error) {
	f := newFile(func() (io.WriteCloser, error) {
		return os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	}, writeDeadline)

	if err := f.reopen(); err != nil {
		return nil, err
	}

	return f, nil
}

func newFile(open func() (io.WriteCloser, error), deadline time.Duration) *File {
	return &File{
		open: open, deadline: deadline, limit: queueLimit, busy: make(chan struct{}, 1),
	}
}

// Reopen swaps in a freshly opened file, for rotation on SIGHUP.
func (f *File) Reopen() error { return f.reopen() }

func (f *File) reopen() error {
	w, err := f.open()
	if err != nil {
		return err
	}

	f.mu.Lock()
	old := f.w
	f.w = w
	f.mu.Unlock()

	if old != nil {
		ctx, cancel := context.WithTimeout(context.Background(), f.deadline)
		defer cancel()

		return f.closeIdle(ctx, old)
	}

	return nil
}

// closeIdle closes w once no write holds it: a write reads the file under the
// lock but writes outside it. Past the deadline that write has already failed,
// so w is closed regardless.
func (f *File) closeIdle(ctx context.Context, w io.Closer) error {
	select {
	case f.busy <- struct{}{}:
		defer func() { <-f.busy }()
	case <-ctx.Done():
	}

	return w.Close()
}

func (f *File) Write(r Record) error {
	b, err := line(r)
	if err != nil {
		return err
	}

	queued := &queuedWrite{line: b, settled: r.Settled, done: make(chan error, 1)}
	if !f.enqueue(queued) {
		return fmt.Errorf("%w: %d records are already waiting", ErrUnavailable, f.limit)
	}

	timer := time.NewTimer(f.deadline)
	defer timer.Stop()

	select {
	case err := <-queued.done:
		if err != nil {
			return fmt.Errorf("%w: %w", ErrUnavailable, err)
		}

		return nil
	case <-timer.C:
		if r.Settled {
			return fmt.Errorf("%w: still queued after %s", ErrUnavailable, f.deadline)
		}
		if f.withdraw(queued) {
			return fmt.Errorf("%w: a previous write did not complete within %s",
				ErrUnavailable, f.deadline)
		}

		return &AbandonedError{Landed: queued.done, deadline: f.deadline}
	}
}

func (f *File) enqueue(queued *queuedWrite) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	if len(f.queue) >= f.limit {
		if queued.settled {
			f.dropped++
		}

		return false
	}

	f.queue = append(f.queue, queued)
	if f.drained == nil {
		f.drained = make(chan struct{})
		go f.drain()
	}

	return true
}

// withdraw reports whether queued was still waiting, and so will never land.
func (f *File) withdraw(queued *queuedWrite) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	i := slices.Index(f.queue, queued)
	if i < 0 {
		return false
	}
	f.queue = slices.Delete(f.queue, i, i+1)

	return true
}

// drain is the only writer, so a stuck write holds everything queued behind it.
// busy only keeps Reopen and Close from closing the file under a write.
func (f *File) drain() {
	for {
		next, dropped, ok := f.take()
		if !ok {
			return
		}

		err := f.writeOut(next, dropped)

		lost := dropped
		if next.settled {
			lost++
		}
		if err != nil && lost > 0 {
			f.account(next, lost, err)
		}

		next.done <- err
	}
}

// take is the next record, or when the queue is empty but records were lost, an
// empty one so the count still goes out. It ends the drain when there's neither.
func (f *File) take() (*queuedWrite, int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	dropped := f.dropped
	f.dropped = 0

	if len(f.queue) > 0 {
		next := f.queue[0]
		f.queue[0] = nil
		f.queue = f.queue[1:]

		return next, dropped, true
	}
	if dropped > 0 {
		return &queuedWrite{done: make(chan error, 1)}, dropped, true
	}

	close(f.drained)
	f.drained = nil

	return nil, 0, false
}

// account carries a loss to the next write, unless this was the last chance.
func (f *File) account(failed *queuedWrite, lost int, err error) {
	if failed.line == nil {
		slog.Error("audit records lost and not reported", "count", lost, "error", err)
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropped += lost
}

// writeOut writes the note and the record in one call: a Reopen between two
// would close the file under the second.
func (f *File) writeOut(next *queuedWrite, dropped int) error {
	b := next.line
	if dropped > 0 {
		b, _ = line(Record{Time: time.Now(), Event: "audit.dropped", Dropped: dropped})
		b = append(b, next.line...)
	}

	f.busy <- struct{}{}
	defer func() { <-f.busy }()

	f.mu.Lock()
	w := f.w
	f.mu.Unlock()
	_, err := w.Write(b)

	return err
}

// AbandonedError is a write given up at its deadline, which goes on aside and
// may still land; Landed yields its result once it ends.
type AbandonedError struct {
	Landed   <-chan error
	deadline time.Duration
}

func (e *AbandonedError) Error() string {
	return fmt.Sprintf("%s: write exceeded %s", ErrUnavailable, e.deadline)
}

func (e *AbandonedError) Unwrap() error { return ErrUnavailable }

// Close gives the queue and the file one deadline, and closes the file regardless.
func (f *File) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), f.deadline)
	defer cancel()

	f.awaitDrained(ctx)

	f.mu.Lock()
	w := f.w
	f.mu.Unlock()

	return f.closeIdle(ctx, w)
}

func (f *File) awaitDrained(ctx context.Context) {
	f.mu.Lock()
	drained := f.drained
	f.mu.Unlock()
	if drained == nil {
		return
	}

	select {
	case <-drained:
	case <-ctx.Done():
		f.mu.Lock()
		waiting := len(f.queue) + 1 // the write drain is stuck on
		f.mu.Unlock()
		slog.ErrorContext(ctx, "audit records not written before closing", "count", waiting)
	}
}
