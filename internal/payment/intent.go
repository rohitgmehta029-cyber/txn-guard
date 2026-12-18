// Package payment holds the PaymentIntent domain model and its state machine.
package payment

import (
	"errors"
	"fmt"
	"time"
)

// Status is the lifecycle state of a payment intent.
type Status string

const (
	StatusRequiresConfirmation Status = "requires_confirmation"
	StatusProcessing           Status = "processing"
	StatusSucceeded            Status = "succeeded"
	StatusFailed               Status = "failed"
	StatusCanceled             Status = "canceled"
)

// allowed lists every legal transition. Anything not listed is rejected,
// so a late or replayed event can never move a finished payment backwards.
var allowed = map[Status][]Status{
	StatusRequiresConfirmation: {StatusProcessing, StatusCanceled},
	StatusProcessing:           {StatusSucceeded, StatusFailed},
}

var (
	ErrInvalidTransition = errors.New("invalid status transition")
	ErrInvalidAmount     = errors.New("amount must be a positive integer in minor units")
	ErrInvalidCurrency   = errors.New("currency must be a 3-letter ISO 4217 code, e.g. INR")
)

// Intent is a request to collect a fixed amount from a customer.
// Amounts are int64 minor units (paise, cents) to avoid floating point errors.
type Intent struct {
	ID            string    `json:"id"`
	Amount        int64     `json:"amount"`
	Currency      string    `json:"currency"`
	CustomerRef   string    `json:"customer_ref,omitempty"`
	Status        Status    `json:"status"`
	FailureReason string    `json:"failure_reason,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// New validates the input and returns an intent waiting for confirmation.
func New(id string, amount int64, currency, customerRef string, now time.Time) (Intent, error) {
	if amount <= 0 {
		return Intent{}, ErrInvalidAmount
	}
	if !validCurrency(currency) {
		return Intent{}, ErrInvalidCurrency
	}
	return Intent{
		ID:          id,
		Amount:      amount,
		Currency:    currency,
		CustomerRef: customerRef,
		Status:      StatusRequiresConfirmation,
		CreatedAt:   now,
		UpdatedAt:   now,
	}, nil
}

// Terminal reports whether no further transitions are possible.
func (s Status) Terminal() bool {
	return len(allowed[s]) == 0
}

// TransitionTo moves the intent to next if the state machine allows it.
func (i *Intent) TransitionTo(next Status, now time.Time) error {
	for _, s := range allowed[i.Status] {
		if s == next {
			i.Status = next
			i.UpdatedAt = now
			return nil
		}
	}
	return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, i.Status, next)
}

func validCurrency(c string) bool {
	if len(c) != 3 {
		return false
	}
	for _, r := range c {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}
