// Package idempotency makes POST requests safe to retry.
//
// Clients send an Idempotency-Key header. The first request with a key runs
// normally and its response is stored; a retry with the same key and body gets
// the stored response back instead of creating a second payment. Reusing a key
// with a different body is rejected, and a retry that arrives while the first
// request is still running gets 409 instead of running twice.
package idempotency

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	HeaderKey      = "Idempotency-Key"
	HeaderReplayed = "Idempotent-Replayed"
	maxKeyLen      = 255
	maxBodyBytes   = 1 << 20
)

type entry struct {
	hash    [32]byte
	done    bool
	status  int
	header  http.Header
	body    []byte
	expires time.Time
}

// Cache stores responses by key. In production this lives in Postgres or Redis
// (with the key scoped to the API client) so it survives restarts and is shared.
type Cache struct {
	mu      sync.Mutex
	entries map[string]*entry
	ttl     time.Duration
	now     func() time.Time
}

func NewCache(ttl time.Duration, now func() time.Time) *Cache {
	return &Cache{entries: map[string]*entry{}, ttl: ttl, now: now}
}

// Middleware wraps handlers that must be idempotent. It only applies to POST.
func (c *Cache) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		key := r.Header.Get(HeaderKey)
		if key == "" || len(key) > maxKeyLen {
			writeError(w, http.StatusBadRequest, "Idempotency-Key header is required (max 255 characters)")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
		if err != nil {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))

		scope := r.URL.Path + "|" + key
		hash := sha256.Sum256(body)

		c.mu.Lock()
		c.evictExpired()
		if e, ok := c.entries[scope]; ok {
			hashMatches, done := e.hash == hash, e.done
			status, header, stored := e.status, e.header, e.body
			c.mu.Unlock()
			switch {
			case !hashMatches:
				writeError(w, http.StatusUnprocessableEntity, "Idempotency-Key was already used with a different request body")
			case !done:
				writeError(w, http.StatusConflict, "a request with this Idempotency-Key is still in progress")
			default:
				for k, v := range header {
					w.Header()[k] = v
				}
				w.Header().Set(HeaderReplayed, "true")
				w.WriteHeader(status)
				_, _ = w.Write(stored)
			}
			return
		}
		c.entries[scope] = &entry{hash: hash, expires: c.now().Add(c.ttl)}
		c.mu.Unlock()

		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		finished := false
		defer func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			// Server errors and panics are not cached, so the client can retry.
			if !finished || rec.status >= 500 {
				delete(c.entries, scope)
				return
			}
			e := c.entries[scope]
			e.done, e.status, e.header, e.body = true, rec.status, w.Header().Clone(), rec.buf.Bytes()
		}()
		next.ServeHTTP(rec, r)
		finished = true
	})
}

func (c *Cache) evictExpired() {
	now := c.now()
	for k, e := range c.entries {
		if e.done && now.After(e.expires) {
			delete(c.entries, k)
		}
	}
}

type recorder struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (r *recorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	r.buf.Write(b)
	return r.ResponseWriter.Write(b)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": msg}})
}
