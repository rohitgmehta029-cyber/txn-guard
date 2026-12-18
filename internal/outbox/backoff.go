package outbox

import (
	"math/rand/v2"
	"time"
)

// Backoff computes exponential delays with "equal jitter": half the delay is
// fixed and half is random. Jitter stops many failed deliveries from retrying
// at the same instant and hammering a recovering merchant.
type Backoff struct {
	Base time.Duration
	Max  time.Duration
	// Rand returns a value in [0, n). Defaults to math/rand; tests inject their own.
	Rand func(n int64) int64
}

// Delay returns the wait before the next try, given the attempts made so far (>= 1).
func (b Backoff) Delay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := b.Base
	for i := 1; i < attempt && d < b.Max; i++ {
		d *= 2
	}
	if d > b.Max {
		d = b.Max
	}
	half := d / 2
	if half <= 0 {
		return d
	}
	rnd := b.Rand
	if rnd == nil {
		rnd = rand.Int64N
	}
	return half + time.Duration(rnd(int64(half)))
}
