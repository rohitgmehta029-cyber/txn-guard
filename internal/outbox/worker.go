package outbox

import (
	"context"
	"log/slog"
	"time"
)

// Sender delivers one message. Any error means "try again later".
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// Worker polls the queue and delivers due messages.
type Worker struct {
	Queue        Queue
	Sender       Sender
	Backoff      Backoff
	MaxAttempts  int
	BatchSize    int
	Lease        time.Duration
	PollInterval time.Duration
	Now          func() time.Time
	Logger       *slog.Logger
}

// RunOnce delivers one batch and returns how many messages were delivered.
func (w *Worker) RunOnce(ctx context.Context) int {
	delivered := 0
	for _, m := range w.Queue.ClaimDue(w.Now(), w.BatchSize, w.Lease) {
		err := w.Sender.Send(ctx, m)
		switch {
		case err == nil:
			w.Queue.Complete(m.ID)
			delivered++
		case m.Attempts >= w.MaxAttempts:
			w.Queue.Bury(m.ID, err.Error())
			w.Logger.Error("outbox message dead-lettered", "id", m.ID, "type", m.EventType, "attempts", m.Attempts, "err", err)
		default:
			next := w.Now().Add(w.Backoff.Delay(m.Attempts))
			w.Queue.Retry(m.ID, next, err.Error())
			w.Logger.Warn("outbox delivery failed, will retry", "id", m.ID, "attempts", m.Attempts, "next_attempt_at", next, "err", err)
		}
	}
	return delivered
}

// Run polls until ctx is canceled.
func (w *Worker) Run(ctx context.Context) {
	t := time.NewTicker(w.PollInterval)
	defer t.Stop()
	for {
		w.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
