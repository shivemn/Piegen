package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/shivemn/piegen/gateway/internal/logging"
)

const canary = "whsec-canary-9f8e7d6c5b4a"

// A secret planted in a log is found, however it got there.
func TestPlantedSecretsAreFound(t *testing.T) {
	planted := []struct{ line, what string }{
		{`{"msg":"using whsec-canary-9f8e7d6c5b4a"}`, "the value of PIEGEN_WEBHOOK_SECRET"},
		{`{"msg":"connect","err":"dial postgres://piegen:hunter2@db/piegen"}`, "a password in a URL"},
		{`{"msg":"model","err":"401: Authorization: Bearer abcdefgh12345678"}`, "a bearer token"},
		{`{"msg":"bad key","detail":"-----BEGIN PRIVATE KEY-----"}`, "a private key"},
		{`{"msg":"model","key":"sk-or-v1-0123456789abcdef0123"}`, "an OpenRouter or OpenAI key"},
		{`{"msg":"approval","token":"tok_0123456789"}`, "a secret-named field"},
		{`{"msg":"pin set","user_pin":"1234"}`, "a secret-named field"},
	}
	for _, p := range planted {
		fs, err := Scan("x.log", strings.NewReader(p.line+"\n"), map[string]string{"PIEGEN_WEBHOOK_SECRET": canary})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range fs {
			found = found || f.What == p.what
		}
		if !found {
			t.Errorf("missed %s in %s (found %v)", p.what, p.line, fs)
		}
	}
}

// What the services' redactor writes passes, and so do ordinary lines.
func TestRedactedLogsPass(t *testing.T) {
	var b bytes.Buffer
	l := logging.New(&b, canary)
	l.Warn("webhook refused", "err", "signed with "+canary)
	l.Error("connect", "err", "dial postgres://piegen:hunter2@db/piegen")
	l.Warn("model", "err", "Authorization: Bearer abcdefgh12345678")
	l.Info("pin set", "pin", "1234", "token", "tok_0123456789")
	l.Info("rail rejected payment", "intent", "int_5f2a9c0e1b7d4e3fa8c2", "key_id", "rk_1", slog.Int("amount_paise", 16400))
	fs, err := Scan("gateway.log", &b, map[string]string{"PIEGEN_WEBHOOK_SECRET": canary})
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 0 {
		t.Fatalf("findings in a redacted log: %v\n%s", fs, b.String())
	}
}
