// Command piegen-receipt checks a signed receipt offline, like
// scripts/verify_receipt.py but with no Python needed.
//
//	go run ./gateway/cmd/piegen-receipt receipt.json <public key, base64>
//
// The public key is served at GET /v1/receipts/key.
package main

import (
	"encoding/base64"
	"fmt"
	"os"

	"github.com/shivemn/piegen/gateway/internal/receipt"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: piegen-receipt RECEIPT.json PUBLIC_KEY_BASE64")
		os.Exit(2)
	}
	doc, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	pub, err := base64.StdEncoding.DecodeString(os.Args[2])
	if err != nil || len(pub) != 32 {
		fmt.Fprintln(os.Stderr, "the public key must be 32 bytes, base64")
		os.Exit(2)
	}
	r, err := receipt.Verify(pub, doc)
	if err != nil {
		fmt.Println("INVALID:", err)
		os.Exit(1)
	}
	verdict := "undecided"
	if r.Decision != nil {
		verdict = r.Decision.Verdict
	}
	fmt.Printf("VALID: %s paid %.2f INR to %s, state %s, decision %s, %d ledger row(s), issued %s\n",
		r.IntentID, float64(r.AmountPaise)/100, r.PayeeVPA, r.State, verdict, len(r.Ledger), r.IssuedAt)
}
