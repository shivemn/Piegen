package webhook

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSignAndVerify(t *testing.T) {
	secret := []byte("whsec_test")
	body := []byte(`{"id":"evt_1","type":"payment.succeeded"}`)
	now := time.Unix(1_764_744_000, 0)
	header := Sign(secret, now, body)

	tests := []struct {
		name    string
		secret  []byte
		header  string
		body    []byte
		now     time.Time
		wantErr error
	}{
		{"valid", secret, header, body, now, nil},
		{"valid a little later", secret, header, body, now.Add(4 * time.Minute), nil},
		{"body edited", secret, header, []byte(`{"id":"evt_1","type":"payment.failed"}`), now, ErrBadSignature},
		{"wrong secret", []byte("other"), header, body, now, ErrBadSignature},
		{"replayed too late", secret, header, body, now.Add(6 * time.Minute), ErrTooOld},
		{"from the future", secret, header, body, now.Add(-6 * time.Minute), ErrTooOld},
		{"timestamp swapped", secret, strings.Replace(header, "t=1764744000", "t=1764744001", 1), body, now, ErrBadSignature},
		{"missing", secret, "", body, now, ErrMissing},
		{"no v1", secret, "t=1764744000", body, now, ErrMalformed},
		{"no t", secret, "v1=abcd", body, now, ErrMalformed},
		{"bad hex", secret, "t=1764744000,v1=zz", body, now, ErrMalformed},
		{"junk", secret, "hello", body, now, ErrMalformed},
		{"rotated secret, second v1 matches", secret, "t=1764744000,v1=00ff," + strings.Split(header, ",")[1], body, now, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Verify(tt.secret, tt.header, tt.body, tt.now, DefaultTolerance)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Verify = %v, want %v", err, tt.wantErr)
			}
		})
	}
}
