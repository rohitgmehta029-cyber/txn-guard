// Package signature signs and verifies webhook payloads with HMAC-SHA256.
//
// The header looks like "t=1700000000,v1=<hex>". The timestamp is part of the
// signed content, so an attacker cannot replay an old payload with a new
// timestamp, and Verify rejects timestamps outside a tolerance window.
package signature

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

// HeaderName is the HTTP header that carries the signature.
const HeaderName = "X-Signature"

var (
	ErrMissing          = errors.New("signature header missing")
	ErrMalformed        = errors.New("signature header malformed")
	ErrOutsideTolerance = errors.New("signature timestamp outside tolerance")
	ErrMismatch         = errors.New("signature mismatch")
)

func compute(secret []byte, ts int64, body []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return mac.Sum(nil)
}

// Header returns the signature header value for body at time now.
func Header(secret []byte, now time.Time, body []byte) string {
	ts := now.Unix()
	return "t=" + strconv.FormatInt(ts, 10) + ",v1=" + hex.EncodeToString(compute(secret, ts, body))
}

// Verify checks header against body. Several v1 values are accepted so a
// sender can sign with an old and a new secret while rotating keys.
func Verify(secret []byte, header string, body []byte, now time.Time, tolerance time.Duration) error {
	if header == "" {
		return ErrMissing
	}
	var (
		ts    int64
		hasTS bool
		sigs  [][]byte
	)
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return ErrMalformed
		}
		switch k {
		case "t":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return ErrMalformed
			}
			ts, hasTS = n, true
		case "v1":
			b, err := hex.DecodeString(v)
			if err != nil {
				return ErrMalformed
			}
			sigs = append(sigs, b)
		}
	}
	if !hasTS || len(sigs) == 0 {
		return ErrMalformed
	}
	age := now.Sub(time.Unix(ts, 0))
	if age > tolerance || age < -tolerance {
		return ErrOutsideTolerance
	}
	want := compute(secret, ts, body)
	for _, s := range sigs {
		if hmac.Equal(s, want) { // constant-time comparison
			return nil
		}
	}
	return ErrMismatch
}
