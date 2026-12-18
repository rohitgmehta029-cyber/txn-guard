package payment

import (
	"errors"
	"testing"
	"time"
)

func TestNewValidates(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name     string
		amount   int64
		currency string
		want     error
	}{
		{"ok", 1000, "INR", nil},
		{"zero amount", 0, "INR", ErrInvalidAmount},
		{"negative amount", -5, "INR", ErrInvalidAmount},
		{"lowercase currency", 1000, "inr", ErrInvalidCurrency},
		{"short currency", 1000, "IN", ErrInvalidCurrency},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New("pi_1", tc.amount, tc.currency, "", now)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestTransitions(t *testing.T) {
	cases := []struct {
		from, to Status
		ok       bool
	}{
		{StatusRequiresConfirmation, StatusProcessing, true},
		{StatusRequiresConfirmation, StatusCanceled, true},
		{StatusRequiresConfirmation, StatusSucceeded, false},
		{StatusProcessing, StatusSucceeded, true},
		{StatusProcessing, StatusFailed, true},
		{StatusProcessing, StatusCanceled, false},
		{StatusSucceeded, StatusFailed, false},
		{StatusFailed, StatusSucceeded, false},
		{StatusCanceled, StatusProcessing, false},
	}
	for _, tc := range cases {
		t.Run(string(tc.from)+"->"+string(tc.to), func(t *testing.T) {
			i := Intent{Status: tc.from}
			err := i.TransitionTo(tc.to, time.Now())
			if tc.ok && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.ok && !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("expected ErrInvalidTransition, got %v", err)
			}
			if !tc.ok && i.Status != tc.from {
				t.Fatalf("status changed on rejected transition: %s", i.Status)
			}
		})
	}
}

func TestTerminal(t *testing.T) {
	for _, s := range []Status{StatusSucceeded, StatusFailed, StatusCanceled} {
		if !s.Terminal() {
			t.Errorf("%s should be terminal", s)
		}
	}
	if StatusProcessing.Terminal() {
		t.Error("processing should not be terminal")
	}
}
