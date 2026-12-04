// Command piegen-keygen prints new keys.
//
//	go run ./gateway/cmd/piegen-keygen          an Ed25519 key pair for an agent, a user or receipts
//	go run ./gateway/cmd/piegen-keygen -vapid   a VAPID key pair for web push
//
// Ed25519: the public key is registered with the gateway; the private key (a
// 32-byte seed) goes into the MCP server's secret config, or into
// PIEGEN_RECEIPT_KEY, and nowhere else.
//
// VAPID: the private key goes into PIEGEN_VAPID_PRIVATE_KEY. Keep it stable:
// browsers subscribed with its public key, and a new key orphans them.
package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"flag"
	"fmt"
	"os"

	"github.com/shivemn/piegen/gateway/internal/webpush"
)

func main() {
	vapid := flag.Bool("vapid", false, "print a VAPID key pair for web push instead")
	flag.Parse()
	if *vapid {
		v, scalar, err := webpush.GenerateVAPID()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("vapid_public_key=" + webpush.B64.EncodeToString(v.PublicKey()))
		fmt.Println("PIEGEN_VAPID_PRIVATE_KEY=" + webpush.B64.EncodeToString(scalar) + "  # keep secret")
		return
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("public_key=" + base64.StdEncoding.EncodeToString(pub))
	fmt.Println("private_seed=" + base64.StdEncoding.EncodeToString(priv.Seed()) + "  # keep secret")
}
