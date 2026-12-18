// Package outbox delivers events to merchants reliably.
//
// State changes and the events describing them are written in the same
// transaction (the transactional outbox pattern). A worker then delivers
// pending events with retries and exponential backoff, so a crash or a slow
// merchant endpoint never loses an event or blocks the API.
package outbox

import "time"

// Status of an outbox message.
type Status string

const (
	StatusPending   Status = "pending"
	StatusDelivered Status = "delivered"
	StatusDead      Status = "dead" // gave up after MaxAttempts; needs a human
)

// Message is one event waiting to be delivered.
type Message struct {
	ID            string    `json:"id"`
	EventType     string    `json:"event_type"`
	Payload       []byte    `json:"-"`
	Status        Status    `json:"status"`
	Attempts      int       `json:"attempts"`
	NextAttemptAt time.Time `json:"next_attempt_at"`
	LastError     string    `json:"last_error,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// Queue is the storage the worker needs. In Postgres, ClaimDue maps to
// SELECT ... FOR UPDATE SKIP LOCKED so several workers can run safely.
type Queue interface {
	// ClaimDue returns up to limit pending messages due at now, increments
	// their attempt count and hides them for lease so no other worker takes them.
	ClaimDue(now time.Time, limit int, lease time.Duration) []Message
	Complete(id string)
	Retry(id string, next time.Time, errMsg string)
	Bury(id string, errMsg string)
}
