package store

import (
	"errors"
	"testing"
	"time"

	"github.com/rohitgmehta029-cyber/go-payments-service/internal/outbox"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/payment"
)

func TestTxRollsBackOnError(t *testing.T) {
	m := NewMemory()
	boom := errors.New("boom")
	err := m.Tx(func(tx *Tx) error {
		tx.PutIntent(payment.Intent{ID: "pi_1"})
		tx.MarkEventSeen("evt_1")
		tx.Enqueue(outbox.Message{ID: "msg_1", Status: outbox.StatusPending})
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	if _, ok := m.GetIntent("pi_1"); ok {
		t.Error("intent was written despite rollback")
	}
	if len(m.OutboxMessages()) != 0 {
		t.Error("outbox message was written despite rollback")
	}
	_ = m.Tx(func(tx *Tx) error {
		if tx.EventSeen("evt_1") {
			t.Error("event marker was written despite rollback")
		}
		return nil
	})
}

func TestClaimDueLeasesMessages(t *testing.T) {
	m := NewMemory()
	now := time.Unix(1000, 0)
	_ = m.Tx(func(tx *Tx) error {
		tx.Enqueue(outbox.Message{ID: "a", Status: outbox.StatusPending, NextAttemptAt: now})
		tx.Enqueue(outbox.Message{ID: "b", Status: outbox.StatusPending, NextAttemptAt: now.Add(time.Hour)})
		return nil
	})
	got := m.ClaimDue(now, 10, time.Minute)
	if len(got) != 1 || got[0].ID != "a" || got[0].Attempts != 1 {
		t.Fatalf("unexpected claim: %+v", got)
	}
	if again := m.ClaimDue(now, 10, time.Minute); len(again) != 0 {
		t.Fatalf("leased message was claimed twice: %+v", again)
	}
}
