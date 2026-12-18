package signature

import (
	"errors"
	"testing"
	"time"
)

func TestVerify(t *testing.T) {
	secret := []byte("whsec_test")
	body := []byte(`{"id":"evt_1"}`)
	now := time.Unix(1_700_000_000, 0)
	good := Header(secret, now, body)

	cases := []struct {
		name   string
		header string
		body   []byte
		at     time.Time
		want   error
	}{
		{"valid", good, body, now, nil},
		{"valid within tolerance", good, body, now.Add(4 * time.Minute), nil},
		{"missing", "", body, now, ErrMissing},
		{"garbage", "nonsense", body, now, ErrMalformed},
		{"no signature", "t=1700000000", body, now, ErrMalformed},
		{"tampered body", good, []byte(`{"id":"evt_2"}`), now, ErrMismatch},
		{"wrong secret", Header([]byte("other"), now, body), body, now, ErrMismatch},
		{"too old", good, body, now.Add(10 * time.Minute), ErrOutsideTolerance},
		{"from the future", good, body, now.Add(-10 * time.Minute), ErrOutsideTolerance},
		{"key rotation", good + ",v1=" + "00ff", body, now, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Verify(secret, tc.header, tc.body, tc.at, 5*time.Minute)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
