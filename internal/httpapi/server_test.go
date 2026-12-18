package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rohitgmehta029-cyber/go-payments-service/internal/idempotency"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/payment"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/signature"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/store"
)

var secret = []byte("whsec_test")

type harness struct {
	t     *testing.T
	store *store.Memory
	h     http.Handler
	now   time.Time
}

func newHarness(t *testing.T) *harness {
	hs := &harness{t: t, store: store.NewMemory(), now: time.Unix(1_700_000_000, 0)}
	clock := func() time.Time { return hs.now }
	hs.h = New(Config{
		Store:          hs.store,
		Idempotency:    idempotency.NewCache(24*time.Hour, clock),
		ProviderSecret: secret,
		Now:            clock,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}).Handler()
	return hs
}

func (hs *harness) do(method, path, key, body string, header http.Header) (*httptest.ResponseRecorder, map[string]any) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header[k] = v
	}
	if key != "" {
		req.Header.Set(idempotency.HeaderKey, key)
	}
	rr := httptest.NewRecorder()
	hs.h.ServeHTTP(rr, req)
	var out map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	return rr, out
}

func (hs *harness) webhook(eventID, typ, intentID string) *httptest.ResponseRecorder {
	body := `{"id":"` + eventID + `","type":"` + typ + `","data":{"payment_intent_id":"` + intentID + `","failure_reason":"insufficient_funds"}}`
	h := http.Header{}
	h.Set(signature.HeaderName, signature.Header(secret, hs.now, []byte(body)))
	rr, _ := hs.do(http.MethodPost, "/webhooks/provider", "", body, h)
	return rr
}

func (hs *harness) createAndConfirm() string {
	rr, intent := hs.do(http.MethodPost, "/v1/payment_intents", "create-1", `{"amount":49900,"currency":"INR"}`, nil)
	if rr.Code != http.StatusCreated {
		hs.t.Fatalf("create: %d %s", rr.Code, rr.Body)
	}
	id := intent["id"].(string)
	if rr, _ := hs.do(http.MethodPost, "/v1/payment_intents/"+id+"/confirm", "confirm-1", "", nil); rr.Code != http.StatusOK {
		hs.t.Fatalf("confirm: %d %s", rr.Code, rr.Body)
	}
	return id
}

func TestHappyPath(t *testing.T) {
	hs := newHarness(t)
	id := hs.createAndConfirm()

	if rr := hs.webhook("evt_p1", "charge.succeeded", id); rr.Code != http.StatusOK {
		t.Fatalf("webhook: %d %s", rr.Code, rr.Body)
	}
	_, intent := hs.do(http.MethodGet, "/v1/payment_intents/"+id, "", "", nil)
	if intent["status"] != string(payment.StatusSucceeded) {
		t.Fatalf("status = %v", intent["status"])
	}
	var types []string
	for _, m := range hs.store.OutboxMessages() {
		types = append(types, m.EventType)
	}
	want := "payment_intent.created,payment_intent.processing,payment_intent.succeeded"
	if got := strings.Join(types, ","); got != want {
		t.Fatalf("outbox events = %s, want %s", got, want)
	}
}

func TestCreateIsIdempotent(t *testing.T) {
	hs := newHarness(t)
	body := `{"amount":1000,"currency":"INR"}`
	_, first := hs.do(http.MethodPost, "/v1/payment_intents", "same-key", body, nil)
	rr, second := hs.do(http.MethodPost, "/v1/payment_intents", "same-key", body, nil)
	if first["id"] != second["id"] || rr.Header().Get(idempotency.HeaderReplayed) != "true" {
		t.Fatalf("retry created a new intent: %v vs %v", first["id"], second["id"])
	}
	if n := len(hs.store.OutboxMessages()); n != 1 {
		t.Fatalf("got %d outbox events, want 1", n)
	}
}

func TestDuplicateWebhookHasNoSideEffects(t *testing.T) {
	hs := newHarness(t)
	id := hs.createAndConfirm()
	hs.webhook("evt_p1", "charge.succeeded", id)
	before := len(hs.store.OutboxMessages())

	rr := hs.webhook("evt_p1", "charge.succeeded", id)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"duplicate":true`) {
		t.Fatalf("duplicate delivery: %d %s", rr.Code, rr.Body)
	}
	if after := len(hs.store.OutboxMessages()); after != before {
		t.Fatalf("duplicate webhook enqueued %d extra events", after-before)
	}
}

func TestLateConflictingWebhookIsRejected(t *testing.T) {
	hs := newHarness(t)
	id := hs.createAndConfirm()
	hs.webhook("evt_p1", "charge.succeeded", id)
	if rr := hs.webhook("evt_p2", "charge.failed", id); rr.Code != http.StatusConflict {
		t.Fatalf("succeeded payment was moved to failed: %d", rr.Code)
	}
}

func TestWebhookBeforeConfirmIsRetried(t *testing.T) {
	hs := newHarness(t)
	_, intent := hs.do(http.MethodPost, "/v1/payment_intents", "k", `{"amount":1000,"currency":"INR"}`, nil)
	id := intent["id"].(string)

	if rr := hs.webhook("evt_p1", "charge.succeeded", id); rr.Code != http.StatusConflict {
		t.Fatalf("out-of-order webhook: got %d, want 409 so the provider retries", rr.Code)
	}
	hs.do(http.MethodPost, "/v1/payment_intents/"+id+"/confirm", "c", "", nil)
	if rr := hs.webhook("evt_p1", "charge.succeeded", id); rr.Code != http.StatusOK {
		t.Fatalf("retried webhook: %d %s", rr.Code, rr.Body)
	}
}

func TestWebhookSignatureRequired(t *testing.T) {
	hs := newHarness(t)
	id := hs.createAndConfirm()
	body := `{"id":"evt_x","type":"charge.succeeded","data":{"payment_intent_id":"` + id + `"}}`
	h := http.Header{}
	h.Set(signature.HeaderName, signature.Header([]byte("wrong"), hs.now, []byte(body)))
	if rr, _ := hs.do(http.MethodPost, "/webhooks/provider", "", body, h); rr.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rr.Code)
	}
	_, intent := hs.do(http.MethodGet, "/v1/payment_intents/"+id, "", "", nil)
	if intent["status"] != string(payment.StatusProcessing) {
		t.Fatalf("unsigned webhook changed status to %v", intent["status"])
	}
}

func TestValidation(t *testing.T) {
	hs := newHarness(t)
	cases := map[string]string{
		"negative amount": `{"amount":-1,"currency":"INR"}`,
		"bad currency":    `{"amount":100,"currency":"rupees"}`,
		"unknown field":   `{"amount":100,"currency":"INR","amout":5}`,
		"not json":        `amount=100`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if rr, _ := hs.do(http.MethodPost, "/v1/payment_intents", name, body, nil); rr.Code != http.StatusBadRequest {
				t.Fatalf("got %d, want 400", rr.Code)
			}
		})
	}
}

func TestCancelAfterConfirmIsRejected(t *testing.T) {
	hs := newHarness(t)
	id := hs.createAndConfirm()
	if rr, _ := hs.do(http.MethodPost, "/v1/payment_intents/"+id+"/cancel", "x", "", nil); rr.Code != http.StatusConflict {
		t.Fatalf("got %d, want 409", rr.Code)
	}
}

func TestIndexAndUnknownPath(t *testing.T) {
	hs := newHarness(t)
	if rr, body := hs.do(http.MethodGet, "/", "", "", nil); rr.Code != http.StatusOK || body["service"] != "go-payments-service" {
		t.Fatalf("index: %d %v", rr.Code, body)
	}
	if rr, _ := hs.do(http.MethodGet, "/nope", "", "", nil); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown path: got %d, want 404", rr.Code)
	}
}
