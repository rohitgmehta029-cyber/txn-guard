// Package httpapi exposes the payments API and the provider webhook receiver.
package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/rohitgmehta029-cyber/go-payments-service/internal/idempotency"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/outbox"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/payment"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/signature"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/store"
)

var errNotFound = errors.New("payment intent not found")

type Config struct {
	Store          *store.Memory
	Idempotency    *idempotency.Cache
	ProviderSecret []byte
	// SignatureTolerance is how old a provider webhook may be. Defaults to 5 minutes.
	SignatureTolerance time.Duration
	Now                func() time.Time
	Logger             *slog.Logger
}

type Server struct {
	cfg Config
}

func New(cfg Config) *Server {
	if cfg.SignatureTolerance == 0 {
		cfg.SignatureTolerance = 5 * time.Minute
	}
	return &Server{cfg: cfg}
}

func (s *Server) Handler() http.Handler {
	idem := s.cfg.Idempotency.Middleware
	mux := http.NewServeMux()
	mux.Handle("POST /v1/payment_intents", idem(http.HandlerFunc(s.createIntent)))
	mux.Handle("POST /v1/payment_intents/{id}/confirm", idem(s.transition(payment.StatusProcessing, "payment_intent.processing")))
	mux.Handle("POST /v1/payment_intents/{id}/cancel", idem(s.transition(payment.StatusCanceled, "payment_intent.canceled")))
	mux.HandleFunc("GET /v1/payment_intents/{id}", s.getIntent)
	mux.HandleFunc("POST /webhooks/provider", s.providerWebhook)
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	return s.logRequests(mux)
}

// index describes the API so a visitor to the root URL sees what to try.
func (s *Server) index(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"service": "go-payments-service",
		"source":  "https://github.com/rohitgmehta029-cyber/go-payments-service",
		"endpoints": []string{
			"POST /v1/payment_intents (Idempotency-Key header required)",
			"GET  /v1/payment_intents/{id}",
			"POST /v1/payment_intents/{id}/confirm",
			"POST /v1/payment_intents/{id}/cancel",
			"POST /webhooks/provider (signed)",
			"GET  /healthz",
		},
		"note": "Demo instance: in-memory storage, resets on restart.",
	})
}

func (s *Server) createIntent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Amount      int64  `json:"amount"`
		Currency    string `json:"currency"`
		CustomerRef string `json:"customer_ref"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	intent, err := payment.New(newID("pi"), req.Amount, req.Currency, req.CustomerRef, s.cfg.Now())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	err = s.cfg.Store.Tx(func(tx *store.Tx) error {
		tx.PutIntent(intent)
		return s.enqueue(tx, "payment_intent.created", intent)
	})
	if err != nil {
		s.writeTxError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, intent)
}

func (s *Server) getIntent(w http.ResponseWriter, r *http.Request) {
	intent, ok := s.cfg.Store.GetIntent(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, errNotFound.Error())
		return
	}
	writeJSON(w, http.StatusOK, intent)
}

// transition handles client-driven state changes (confirm, cancel).
func (s *Server) transition(to payment.Status, eventType string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var out payment.Intent
		err := s.cfg.Store.Tx(func(tx *store.Tx) error {
			intent, ok := tx.Intent(r.PathValue("id"))
			if !ok {
				return errNotFound
			}
			if err := intent.TransitionTo(to, s.cfg.Now()); err != nil {
				return err
			}
			tx.PutIntent(intent)
			out = intent
			return s.enqueue(tx, eventType, intent)
		})
		if err != nil {
			s.writeTxError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
}

// providerEvent is what the (simulated) payment provider sends us.
type providerEvent struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Data struct {
		PaymentIntentID string `json:"payment_intent_id"`
		FailureReason   string `json:"failure_reason"`
	} `json:"data"`
}

// providerWebhook receives charge outcomes. Providers deliver at least once
// and may retry or reorder, so processing must be idempotent:
//   - the signature is verified before the body is trusted;
//   - the event ID is recorded in the same transaction as the state change,
//     so a duplicate delivery is acknowledged without side effects;
//   - a non-2xx response asks the provider to retry later.
func (s *Server) providerWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "body too large")
		return
	}
	if err := signature.Verify(s.cfg.ProviderSecret, r.Header.Get(signature.HeaderName), body, s.cfg.Now(), s.cfg.SignatureTolerance); err != nil {
		s.cfg.Logger.Warn("rejected provider webhook", "err", err)
		writeError(w, http.StatusUnauthorized, "invalid signature")
		return
	}
	var ev providerEvent
	if err := json.Unmarshal(body, &ev); err != nil || ev.ID == "" || ev.Data.PaymentIntentID == "" {
		writeError(w, http.StatusBadRequest, "malformed event")
		return
	}

	var to payment.Status
	switch ev.Type {
	case "charge.succeeded":
		to = payment.StatusSucceeded
	case "charge.failed":
		to = payment.StatusFailed
	default:
		// Acknowledge event types we don't handle so the provider stops retrying them.
		writeJSON(w, http.StatusOK, map[string]any{"received": true, "ignored": true})
		return
	}

	duplicate := false
	err = s.cfg.Store.Tx(func(tx *store.Tx) error {
		if tx.EventSeen(ev.ID) {
			duplicate = true
			return nil
		}
		intent, ok := tx.Intent(ev.Data.PaymentIntentID)
		if !ok {
			return errNotFound
		}
		if intent.Status == to {
			// Same outcome reported under a different event ID: nothing to do.
			tx.MarkEventSeen(ev.ID)
			duplicate = true
			return nil
		}
		if err := intent.TransitionTo(to, s.cfg.Now()); err != nil {
			return err
		}
		if to == payment.StatusFailed {
			intent.FailureReason = ev.Data.FailureReason
		}
		tx.PutIntent(intent)
		tx.MarkEventSeen(ev.ID)
		return s.enqueue(tx, "payment_intent."+string(to), intent)
	})
	if err != nil {
		s.writeTxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"received": true, "duplicate": duplicate})
}

// enqueue writes the merchant-facing event in the same transaction as the change.
func (s *Server) enqueue(tx *store.Tx, eventType string, intent payment.Intent) error {
	now := s.cfg.Now()
	id := newID("evt")
	payload, err := json.Marshal(map[string]any{
		"id":         id,
		"type":       eventType,
		"created_at": now,
		"data":       intent,
	})
	if err != nil {
		return err
	}
	tx.Enqueue(outbox.Message{
		ID:            id,
		EventType:     eventType,
		Payload:       payload,
		Status:        outbox.StatusPending,
		NextAttemptAt: now,
		CreatedAt:     now,
	})
	return nil
}

func (s *Server) writeTxError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, payment.ErrInvalidTransition):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.cfg.Logger.Error("transaction failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		s.cfg.Logger.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.status, "duration_ms", time.Since(start).Milliseconds())
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func newID(prefix string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"message": msg}})
}
