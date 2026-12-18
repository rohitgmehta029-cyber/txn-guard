package outbox

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/rohitgmehta029-cyber/go-payments-service/internal/signature"
)

// HTTPSender POSTs signed events to a merchant endpoint. The event ID is sent
// so the merchant can drop duplicates: delivery is at-least-once.
type HTTPSender struct {
	URL    string
	Secret []byte
	Client *http.Client
	Now    func() time.Time
}

func (s *HTTPSender) Send(ctx context.Context, m Message) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, bytes.NewReader(m.Payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Event-Id", m.ID)
	req.Header.Set("X-Event-Type", m.EventType)
	req.Header.Set(signature.HeaderName, signature.Header(s.Secret, s.Now(), m.Payload))

	resp, err := s.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("merchant endpoint returned %d", resp.StatusCode)
	}
	return nil
}

// LogSender just logs events. Used when no merchant URL is configured.
type LogSender struct{ Logger *slog.Logger }

func (s LogSender) Send(_ context.Context, m Message) error {
	s.Logger.Info("event", "id", m.ID, "type", m.EventType, "payload", string(m.Payload))
	return nil
}
