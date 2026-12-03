// Package policyfiles embeds the Rego policy so the gateway binary carries it.
// Edit the .rego files here; run `opa test gateway/policy` (or `go test
// ./gateway/internal/policy`) after every change.
package policyfiles

import "embed"

// FS holds every .rego file in this folder, tests included.
//
//go:embed *.rego
var FS embed.FS
