package main

import (
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"
)

func TestDemoPreflight(t *testing.T) {
	for k, v := range map[string]string{
		"PIEGEN_DEMO_RESET": "dedicated-stores", "PIEGEN_DATABASE_URL": "postgres://example", "PIEGEN_REDIS_URL": "redis://example",
		"PIEGEN_RAIL_URL": "http://localhost:8081", "PIEGEN_WEBHOOK_SECRET": strings.Repeat("w", 32),
		"PIEGEN_DEMO_SHOPS_URL": "http://localhost:8081", "PIEGEN_DEMO_SECRET": strings.Repeat("x", 32),
		"PIEGEN_RECEIPT_KEY": base64.StdEncoding.EncodeToString(make([]byte, 32)), "PIEGEN_MIGRATE": "true",
		"PIEGEN_RAZORPAY_KEY_ID": "", "PIEGEN_VAPID_PRIVATE_KEY": "",
	} {
		t.Setenv(k, v)
	}
	if err := checkDemoConfig(slog.Default()); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"PIEGEN_DEMO_RESET": "", "PIEGEN_DEMO_SECRET": "short", "PIEGEN_WEBHOOK_SECRET": "", "PIEGEN_MIGRATE": "false", "PIEGEN_RAIL_URL": "", "PIEGEN_RAZORPAY_KEY_ID": "rzp_test_example", "PIEGEN_RECEIPT_KEY": "invalid", "PIEGEN_DATABASE_URL": ""} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if checkDemoConfig(slog.Default()) == nil {
				t.Fatal("accepted unsafe demo config")
			}
		})
	}
}
