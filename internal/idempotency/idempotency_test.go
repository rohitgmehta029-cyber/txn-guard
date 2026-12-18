package idempotency

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func post(h http.Handler, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/things", strings.NewReader(body))
	if key != "" {
		req.Header.Set(HeaderKey, key)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestReplayReturnsStoredResponse(t *testing.T) {
	var calls atomic.Int32
	h := NewCache(time.Hour, time.Now).Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"call":`+string(rune('0'+n))+`}`)
	}))

	first := post(h, "k1", `{"amount":100}`)
	second := post(h, "k1", `{"amount":100}`)
	if calls.Load() != 1 {
		t.Fatalf("handler ran %d times, want 1", calls.Load())
	}
	if second.Code != http.StatusCreated || second.Body.String() != first.Body.String() {
		t.Fatalf("replay = %d %q, want %d %q", second.Code, second.Body, first.Code, first.Body)
	}
	if second.Header().Get(HeaderReplayed) != "true" {
		t.Error("replayed response should be marked")
	}
}

func TestKeyReuseWithDifferentBody(t *testing.T) {
	h := NewCache(time.Hour, time.Now).Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	post(h, "k1", `{"amount":100}`)
	if rr := post(h, "k1", `{"amount":999}`); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("got %d, want 422", rr.Code)
	}
}

func TestMissingKey(t *testing.T) {
	h := NewCache(time.Hour, time.Now).Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	if rr := post(h, "", `{}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rr.Code)
	}
}

func TestConcurrentRequestGetsConflict(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	h := NewCache(time.Hour, time.Now).Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
	}))
	done := make(chan struct{})
	go func() { post(h, "k1", `{}`); close(done) }()
	<-started
	if rr := post(h, "k1", `{}`); rr.Code != http.StatusConflict {
		t.Fatalf("got %d, want 409 while first request is in flight", rr.Code)
	}
	close(release)
	<-done
}

func TestServerErrorsAreNotCached(t *testing.T) {
	var calls atomic.Int32
	h := NewCache(time.Hour, time.Now).Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	post(h, "k1", `{}`)
	if rr := post(h, "k1", `{}`); rr.Code != http.StatusOK || calls.Load() != 2 {
		t.Fatalf("retry after 500 should run again: code %d, calls %d", rr.Code, calls.Load())
	}
}

func TestExpiredKeysAreEvicted(t *testing.T) {
	now := time.Unix(0, 0)
	var calls atomic.Int32
	h := NewCache(time.Hour, func() time.Time { return now }).Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	post(h, "k1", `{}`)
	now = now.Add(2 * time.Hour)
	post(h, "k1", `{}`)
	if calls.Load() != 2 {
		t.Fatalf("handler ran %d times, want 2 after expiry", calls.Load())
	}
}
