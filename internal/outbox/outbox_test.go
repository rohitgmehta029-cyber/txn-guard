package outbox

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

func TestBackoffDelay(t *testing.T) {
	b := Backoff{Base: time.Second, Max: 30 * time.Second, Rand: func(n int64) int64 { return n - 1 }}
	noJitter := Backoff{Base: time.Second, Max: 30 * time.Second, Rand: func(int64) int64 { return 0 }}
	for attempt, wantMax := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 6: 30 * time.Second, 50: 30 * time.Second} {
		hi, lo := b.Delay(attempt), noJitter.Delay(attempt)
		if hi > wantMax || lo < wantMax/2 {
			t.Errorf("attempt %d: delay range [%v, %v] outside [%v, %v]", attempt, lo, hi, wantMax/2, wantMax)
		}
	}
}

// memQueue is a tiny Queue for testing the worker in isolation.
type memQueue struct {
	mu   sync.Mutex
	msgs map[string]*Message
}

func (q *memQueue) ClaimDue(now time.Time, limit int, lease time.Duration) []Message {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []Message
	for _, m := range q.msgs {
		if m.Status == StatusPending && !m.NextAttemptAt.After(now) && len(out) < limit {
			m.Attempts++
			m.NextAttemptAt = now.Add(lease)
			out = append(out, *m)
		}
	}
	return out
}
func (q *memQueue) Complete(id string) { q.msgs[id].Status = StatusDelivered }
func (q *memQueue) Retry(id string, next time.Time, e string) {
	q.msgs[id].NextAttemptAt, q.msgs[id].LastError = next, e
}
func (q *memQueue) Bury(id, e string) { q.msgs[id].Status, q.msgs[id].LastError = StatusDead, e }

type flakySender struct{ failures int }

func (s *flakySender) Send(context.Context, Message) error {
	if s.failures > 0 {
		s.failures--
		return errors.New("connection refused")
	}
	return nil
}

func newWorker(q Queue, s Sender, clock *time.Time) *Worker {
	return &Worker{
		Queue: q, Sender: s, MaxAttempts: 3, BatchSize: 10, Lease: time.Minute,
		Backoff: Backoff{Base: time.Second, Max: time.Minute, Rand: func(int64) int64 { return 0 }},
		Now:     func() time.Time { return *clock },
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestWorkerRetriesThenDelivers(t *testing.T) {
	clock := time.Unix(0, 0)
	q := &memQueue{msgs: map[string]*Message{"evt_1": {ID: "evt_1", Status: StatusPending}}}
	w := newWorker(q, &flakySender{failures: 2}, &clock)

	if n := w.RunOnce(context.Background()); n != 0 {
		t.Fatalf("first attempt should fail, delivered %d", n)
	}
	if n := w.RunOnce(context.Background()); n != 0 {
		t.Fatal("message must not be retried before its backoff elapses")
	}
	clock = clock.Add(time.Hour)
	w.RunOnce(context.Background()) // second failure
	clock = clock.Add(time.Hour)
	if n := w.RunOnce(context.Background()); n != 1 {
		t.Fatalf("third attempt should deliver, delivered %d", n)
	}
	if m := q.msgs["evt_1"]; m.Status != StatusDelivered || m.Attempts != 3 {
		t.Fatalf("got status %s after %d attempts", m.Status, m.Attempts)
	}
}

func TestWorkerDeadLettersAfterMaxAttempts(t *testing.T) {
	clock := time.Unix(0, 0)
	q := &memQueue{msgs: map[string]*Message{"evt_1": {ID: "evt_1", Status: StatusPending}}}
	w := newWorker(q, &flakySender{failures: 100}, &clock)
	for i := 0; i < 5; i++ {
		w.RunOnce(context.Background())
		clock = clock.Add(time.Hour)
	}
	if m := q.msgs["evt_1"]; m.Status != StatusDead || m.Attempts != 3 {
		t.Fatalf("got status %s after %d attempts, want dead after 3", m.Status, m.Attempts)
	}
}
