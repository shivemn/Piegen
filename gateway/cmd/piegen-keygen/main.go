// Command piegen-keygen prints a new Ed25519 key pair for an agent or a user.
//
//	go run ./gateway/cmd/piegen-keygen
//
// The public key is registered with the gateway; the private key (a 32-byte
// seed) goes into the MCP server's secret config and nowhere else.
package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"os"
)

func main() {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("public_key=" + base64.StdEncoding.EncodeToString(pub))
	fmt.Println("private_seed=" + base64.StdEncoding.EncodeToString(priv.Seed()) + "  # keep secret")
}
