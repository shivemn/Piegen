package logging

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const webhookSecret = "whsec-canary-0123456789abcdef"

func logged(t *testing.T, f func(l *slog.Logger)) string {
	t.Helper()
	var b bytes.Buffer
	f(New(&b, webhookSecret, "", "ab")) // empty and short secrets are ignored
	return b.String()
}

func TestSecretsNeverReachTheLog(t *testing.T) {
	cases := []struct {
		name, secret string
		log          func(l *slog.Logger)
	}{
		{"configured secret in a message", webhookSecret, func(l *slog.Logger) { l.Info("using " + webhookSecret) }},
		{"configured secret in an error", webhookSecret, func(l *slog.Logger) {
			l.Warn("webhook refused", "err", fmt.Errorf("signing with %q failed", webhookSecret))
		}},
		{"secret-named key", "1234", func(l *slog.Logger) { l.Info("pin set", "pin", "1234") }},
		{"secret-named key with a number", "4321", func(l *slog.Logger) { l.Info("pin set", "user_pin", 4321) }},
		{"password in a database URL", "hunter2pw", func(l *slog.Logger) {
			l.Error("connect", "err", errors.New(`dial postgres://piegen:hunter2pw@db:5432/piegen failed`))
		}},
		{"password in a Redis URL", "redispass", func(l *slog.Logger) { l.Info("redis", "url", "redis://:redispass@cache:6379/0") }},
		{"token in a query", "abc123secretvalue", func(l *slog.Logger) {
			l.Warn("approval", "link", "https://piegen.dev/approve?token=abc123secretvalue&x=1")
		}},
		{"bearer token", "sk-or-v1-deadbeefcafe", func(l *slog.Logger) {
			l.Warn("model call", "err", errors.New("401 for Authorization: Bearer sk-or-v1-deadbeefcafe"))
		}},
		{"push endpoint", "dQw4w9WgXcQ_c2VjcmV0LXB1c2gtdG9rZW4tZm9yLXRlc3Rz", func(l *slog.Logger) {
			l.Warn("push failed", "err", errors.New(`Post "https://fcm.googleapis.com/fcm/send/dQw4w9WgXcQ_c2VjcmV0LXB1c2gtdG9rZW4tZm9yLXRlc3Rz": EOF`))
		}},
		{"private key", "MC4CAQAwBQYDK2VwBCIEI", func(l *slog.Logger) {
			l.Error("bad key", "detail", "-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEI\n-----END PRIVATE KEY-----")
		}},
		{"signature header", "c2lnbmF0dXJlLXZhbHVl", func(l *slog.Logger) {
			l.Warn("refused", "err", errors.New("Piegen-Signature: c2lnbmF0dXJlLXZhbHVl does not verify"))
		}},
		{"inside a group", webhookSecret, func(l *slog.Logger) {
			l.Info("config", slog.Group("rail", slog.String("note", "secret is "+webhookSecret)))
		}},
		{"through With", webhookSecret, func(l *slog.Logger) { l.With("note", webhookSecret).Info("x") }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := logged(t, c.log)
			if strings.Contains(out, c.secret) {
				t.Fatalf("secret in the log: %s", out)
			}
			if !strings.Contains(out, Mask) {
				t.Fatalf("nothing marked as redacted: %s", out)
			}
		})
	}
}

func TestOrdinaryLinesAreLeftAlone(t *testing.T) {
	out := logged(t, func(l *slog.Logger) {
		l.Info("rail rejected payment", "intent", "int_5f2a9c0e1b7d4e3fa8c2", "code", "INSUFFICIENT_FUNDS",
			"key_id", "rk_1a2b3c", "amount_paise", 16400, "url", "http://127.0.0.1:8090/pay")
	})
	for _, want := range []string{`"intent":"int_5f2a9c0e1b7d4e3fa8c2"`, `"key_id":"rk_1a2b3c"`, `"amount_paise":16400`, `"url":"http://127.0.0.1:8090/pay"`} {
		if !strings.Contains(out, want) {
			t.Errorf("lost %s in %s", want, out)
		}
	}
	if strings.Contains(out, Mask) {
		t.Errorf("redacted something harmless: %s", out)
	}
}

func TestSecretsFromURL(t *testing.T) {
	if got := SecretsFromURL("postgres://piegen:s3cret@db/piegen"); len(got) != 1 || got[0] != "s3cret" {
		t.Fatalf("got %v", got)
	}
	if got := SecretsFromURL("redis://localhost:6379/0"); got != nil {
		t.Fatalf("got %v", got)
	}
}
