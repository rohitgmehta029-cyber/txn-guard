// Package store is an in-memory store with transactional semantics.
//
// It is deliberately small. Tx mirrors a SQL transaction: writes are staged
// and only applied if the function returns nil, so an intent update, the
// "event seen" marker and the outbox message always land together or not at all.
// Swapping in Postgres means implementing the same methods with BEGIN/COMMIT.
package store

import (
	"sync"
	"time"

	"github.com/rohitgmehta029-cyber/go-payments-service/internal/outbox"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/payment"
)

type Memory struct {
	mu      sync.Mutex
	intents map[string]payment.Intent
	events  map[string]struct{}
	outbox  map[string]*outbox.Message
	order   []string // outbox IDs in insertion order (FIFO delivery)
}

func NewMemory() *Memory {
	return &Memory{
		intents: map[string]payment.Intent{},
		events:  map[string]struct{}{},
		outbox:  map[string]*outbox.Message{},
	}
}

func (m *Memory) GetIntent(id string) (payment.Intent, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i, ok := m.intents[id]
	return i, ok
}

// Tx runs fn with exclusive access and commits its writes only if it returns nil.
func (m *Memory) Tx(fn func(*Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &Tx{m: m, intents: map[string]payment.Intent{}, events: map[string]struct{}{}}
	if err := fn(tx); err != nil {
		return err // rollback: staged writes are dropped
	}
	for id, i := range tx.intents {
		m.intents[id] = i
	}
	for id := range tx.events {
		m.events[id] = struct{}{}
	}
	for _, msg := range tx.msgs {
		msg := msg
		m.outbox[msg.ID] = &msg
		m.order = append(m.order, msg.ID)
	}
	return nil
}

// Tx stages writes until the surrounding Memory.Tx commits.
type Tx struct {
	m       *Memory
	intents map[string]payment.Intent
	events  map[string]struct{}
	msgs    []outbox.Message
}

func (tx *Tx) Intent(id string) (payment.Intent, bool) {
	if i, ok := tx.intents[id]; ok {
		return i, true
	}
	i, ok := tx.m.intents[id]
	return i, ok
}

func (tx *Tx) PutIntent(i payment.Intent) { tx.intents[i.ID] = i }

func (tx *Tx) EventSeen(id string) bool {
	_, staged := tx.events[id]
	_, stored := tx.m.events[id]
	return staged || stored
}

func (tx *Tx) MarkEventSeen(id string) { tx.events[id] = struct{}{} }

func (tx *Tx) Enqueue(msg outbox.Message) { tx.msgs = append(tx.msgs, msg) }

// --- outbox.Queue ---

func (m *Memory) ClaimDue(now time.Time, limit int, lease time.Duration) []outbox.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []outbox.Message
	for _, id := range m.order {
		if len(out) == limit {
			break
		}
		msg := m.outbox[id]
		if msg.Status != outbox.StatusPending || msg.NextAttemptAt.After(now) {
			continue
		}
		msg.Attempts++
		msg.NextAttemptAt = now.Add(lease)
		out = append(out, *msg)
	}
	return out
}

func (m *Memory) Complete(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.outbox[id].Status = outbox.StatusDelivered
	m.outbox[id].LastError = ""
}

func (m *Memory) Retry(id string, next time.Time, errMsg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.outbox[id].NextAttemptAt = next
	m.outbox[id].LastError = errMsg
}

func (m *Memory) Bury(id string, errMsg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.outbox[id].Status = outbox.StatusDead
	m.outbox[id].LastError = errMsg
}

// OutboxMessages returns a snapshot of all messages, oldest first.
func (m *Memory) OutboxMessages() []outbox.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]outbox.Message, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, *m.outbox[id])
	}
	return out
}
